package changelog

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/elastic/go-freelru"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7/pkg/singleflight"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"

	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/checksum"
	"github.com/0xB1a60/morodb/internal/ioconcurrency"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/internal/vfs"
	"github.com/0xB1a60/morodb/internal/vtracker"
	"github.com/0xB1a60/morodb/pkg/debouncer"
	"github.com/0xB1a60/morodb/pkg/fasttime"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
	"github.com/0xB1a60/morodb/pkg/stopchctx"
)

const (
	Dir = "changelog"

	LogExtension = ".log"

	// Large buffer on purpose: interrupting the list-objects process is costlier (in $) than holding 10k objects in memory
	pipelineChanBuffer = 10_000
)

var (
	ErrConflict = fmt.Errorf("conflict")
)

type Client struct {
	objectStorageClient objectstorage.Client

	vfsClient vfs.Client

	metrics *metrics

	cfg Config

	// read
	syncMu sync.RWMutex

	nextSlowCheckup atomic.Int64

	// syncSF dedupes concurrent syncs. Only key 0 is used because there is a
	// single to sync, so all callers share one in-flight call.
	syncSF singleflight.Group[uint8, *StorageMetadata]

	currentChangelog StorageMetadata

	// lock-free access to version and settings in order to speed up Set
	latestChangelogVersion  atomic.Uint64
	latestChangelogSettings atomic.Pointer[DatabaseSettings]

	lastSetVersion atomic.Uint64

	storage *storage.Storage

	initialMaintenanceRun sync.Once
	initialMaintenanceErr error

	// version - MetadataChange
	pendingMetadata primitive.SyncMap[string, MetadataChange]

	// write
	writeMu sync.RWMutex

	// write timestamps

	// version -> time
	writeTimestamps  *freelru.ShardedLRU[uint64, time.Time]
	writeTimestampSF singleflight.Group[uint64, *objectstorage.DetailedObjectInfo]

	// version -> time
	pendingWriteTimestamps          *primitive.SyncMap[uint64, time.Time]
	pendingWriteTimestampsPersister debouncer.Debouncer

	stopCh chan struct{}
	done   chan struct{}
}

type Config struct {
	MaintenanceInterval time.Duration

	MinioFamilyGapListMitigation bool
}

func New(ctx context.Context, metricProvider metric.MeterProvider, vfsClient vfs.Client, objectStorageClient objectstorage.Client, tracker *vtracker.Client, cfg Config) (*Client, error) {
	if err := vfsClient.Mkdir(Dir); err != nil {
		return nil, fmt.Errorf("creating log dir: %w", err)
	}

	store, err := storage.New(ctx, metricProvider, vfsClient, tracker, cfg.MaintenanceInterval)
	if err != nil {
		return nil, fmt.Errorf("initializing storage: %w", err)
	}

	loaded, err := store.Load(ctx)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("loading changelog: %w", err), store.Close())
	}

	md := StorageMetadata{
		Blocks: loaded.Blocks,
	}
	md.ApplyChange(ParseDatabaseMetadata(loaded.Metadata))

	writeTimestamps, err := freelru.NewSharded[uint64, time.Time](1_000, func(u uint64) uint32 {
		return uint32(u)
	})
	if err != nil {
		// not reachable as the capacity is a valid constant
		log.Panicf("BUG: creating write timestamps lru: %v", err)
	}
	for version, t := range loaded.WriteTimestamps {
		writeTimestamps.Add(version, t)
	}

	m, err := newMetrics(metricProvider)
	if err != nil {
		log.Panicf("BUG: creating metrics: %v", err)
	}

	pendingWriteTimestamps := &primitive.SyncMap[uint64, time.Time]{}

	client := &Client{
		objectStorageClient:    objectStorageClient,
		vfsClient:              vfsClient,
		metrics:                m,
		cfg:                    cfg,
		currentChangelog:       md,
		storage:                store,
		writeTimestamps:        writeTimestamps,
		pendingWriteTimestamps: pendingWriteTimestamps,
		pendingWriteTimestampsPersister: debouncer.New(10*time.Second, time.Minute, func() {
			persistPendingWriteTimestamps(store, pendingWriteTimestamps)
		}),
		stopCh: make(chan struct{}),
		done:   make(chan struct{}),
	}

	if err = client.loadPendingMetadata(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("loading pending metadata: %w", err), store.Close())
	}

	go client.schedulePeriodicCleaning()

	return client, nil
}

func (c *Client) cleanDir() error {
	currentVersion := c.GetLatestKnownVersion()

	files, err := c.vfsClient.ListFiles(Dir)
	if err != nil {
		return fmt.Errorf("listing files: %w", err)
	}

	cutoff := time.Now().Add(-time.Hour)

	for filePath, fileInfo := range files {
		if fileInfo.ModTime().After(cutoff) {
			continue // modified within the last hour - skip it
		}

		if !strings.HasSuffix(filePath, LogExtension) {
			if err = c.vfsClient.Remove(filePath); err != nil {
				return fmt.Errorf("removing file %s: %w", filePath, err)
			}
			continue
		}

		id := positionFromKey(filePath)

		// remove non-committed changelogs
		if _, err = uuid.Parse(id); err == nil {
			if err = c.vfsClient.Remove(filePath); err != nil {
				return fmt.Errorf("removing file %s: %w", filePath, err)
			}
			continue
		}

		// remove old versions
		// these might be left when a download is faster than move when doing same process compaction
		if position := DecodePosition(id); currentVersion > position {

			if err = c.vfsClient.Remove(filePath); err != nil {
				return fmt.Errorf("removing file %s: %w", filePath, err)
			}
		}

	}
	return nil
}

func (c *Client) Sync() (StorageMetadata, error) {
	c.syncMu.RLock()
	currentCl := c.currentChangelog
	c.syncMu.RUnlock()

	// fast
	isFastCheckup := c.CanSkipSync()
	if isFastCheckup {
		cl, err, _ := c.syncSF.Do(0, func() (*StorageMetadata, error) {
			// that started it: cancelling that one request would fail all of them
			checkCtx, cancelCheck := stopchctx.For(c.stopCh)
			defer cancelCheck()

			// check if next position exist
			_, err := c.objectStorageClient.StatObject(checkCtx, LogPath(currentCl.Version+1))
			if err != nil {
				if errors.Is(err, objectstorage.ErrNoSuchKey) {
					c.nextSlowCheckup.Store(fasttime.Now() + time.Minute.Milliseconds())
					// we are up-to-date continue
					return &currentCl, nil
				}
				return nil, fmt.Errorf("checking next log: %w", err)
			}
			return nil, nil
		})
		if err != nil {
			return StorageMetadata{}, err
		}
		if cl != nil && cl.Version >= c.lastSetVersion.Load() {
			return *cl, nil
		}
	}
	c.nextSlowCheckup.Store(fasttime.Now() + time.Minute.Milliseconds())

	c.syncMu.Lock()

	if c.currentChangelog.Version > currentCl.Version {
		cl := c.currentChangelog
		c.syncMu.Unlock()
		return cl, nil
	}

	// slow
	listOpts := objectstorage.ListObjectsOptions{
		Prefix:     new(Dir + "/"),
		StartAfter: new(LogPath(currentCl.Version)),
	}

	listErrCh := make(chan error, 1)
	versionsToDownload := make(chan uint64, pipelineChanBuffer)

	// does not use the user supplied context as in long sync (when there are many changes)
	// the client might timeout which will result in the database never reaching sync state
	processChangesCtx, cancelProcessChanges := stopchctx.For(c.stopCh)
	defer cancelProcessChanges()

	// the list and process stages, waited for before the lock is released so Close finds no sync running
	var pipeline sync.WaitGroup

	isEmpty := true
	if c.cfg.MinioFamilyGapListMitigation {
		versions := make([]uint64, 0)
		objects := c.objectStorageClient.ListObjects(processChangesCtx, listOpts)
		for object, err := range objects {
			if err != nil {
				c.syncMu.Unlock()
				return StorageMetadata{}, fmt.Errorf("listing logs: %w", err)
			}

			versions = append(versions, versionFromKey(object.Key))

			isEmpty = false
		}

		if len(versions) != 0 {
			if isFastCheckup && versions[0]-currentCl.Version > 1 {
				c.metrics.markListGapOccurrence(processChangesCtx)
				c.syncMu.Unlock()
				return c.Sync()
			}

			if !IsSequential(versions) {
				c.metrics.markListGapOccurrence(processChangesCtx)
				c.syncMu.Unlock()
				return c.Sync()
			}
		}

		pipeline.Go(func() {
			defer close(versionsToDownload)

			for _, version := range versions {
				// the download stage stops reading once the sync is cancelled
				select {
				case versionsToDownload <- version:
				case <-processChangesCtx.Done():
					return
				}
			}
		})

	} else {
		pipeline.Go(func() {
			defer close(versionsToDownload)

			objects := c.objectStorageClient.ListObjects(processChangesCtx, listOpts)
			for object, err := range objects {
				if err != nil {
					cancelProcessChanges()
					listErrCh <- fmt.Errorf("listing logs: %w", err)
					return
				}

				isEmpty = false

				// the download stage stops reading once the sync is cancelled
				select {
				case versionsToDownload <- versionFromKey(object.Key):
				case <-processChangesCtx.Done():
					return
				}
			}
		})
	}
	defer c.syncMu.Unlock()
	defer func() {
		cancelProcessChanges()
		pipeline.Wait()
	}()

	currentBlockVersion := c.currentChangelog.BlockVersion

	processCh := make(chan []objectChange, 1)
	processErrCh := make(chan error, 1)
	pipeline.Go(func() {
		changes, err := c.processChanges(processChangesCtx, versionsToDownload)
		if err != nil {
			processErrCh <- fmt.Errorf("processing changes: %w", err)
			return
		}
		processCh <- changes
	})

	select {
	case err := <-listErrCh:
		return StorageMetadata{}, err
	case err := <-processErrCh:
		return StorageMetadata{}, err
	case changes := <-processCh:
		for _, oc := range changes {
			c.currentChangelog.ApplyChange(oc.mc)
			c.currentChangelog.Version = oc.version
		}

		c.latestChangelogVersion.Store(c.currentChangelog.Version)
		c.latestChangelogSettings.Store(new(c.currentChangelog.Settings))
		c.metrics.setChangelog(c.currentChangelog)
	}

	if isEmpty && currentCl.Version == 0 {
		mc := &MetadataChange{
			SettingsCompression: new(true),
			SettingsBlockIndex:  new(true),
		}

		_, err := c.Set(processChangesCtx, true, &currentCl.Version, nil, mc, nil, true)
		if err != nil && !errors.Is(err, ErrConflict) {
			return StorageMetadata{}, fmt.Errorf("writing base: %w", err)
		}

		// the log is not here when another instance wrote the first changelog first, then its metadata is applied
		// instead of our own, or on Windows, where Set does not keep it. Otherwise nothing is downloaded
		firstMc, err := c.downloadChange(processChangesCtx, 1)
		if err != nil {
			return StorageMetadata{}, fmt.Errorf("downloading first changelog: %w", err)
		}

		c.currentChangelog.ApplyChange(*firstMc)
		c.currentChangelog.Version = 1
		c.latestChangelogVersion.Store(c.currentChangelog.Version)
		c.latestChangelogSettings.Store(new(c.currentChangelog.Settings))

		filePath := LogPath(1)

		if err = c.storage.Add(processChangesCtx, c.vfsClient.Resolve(filePath), false, false); err != nil {
			return StorageMetadata{}, fmt.Errorf("adding first changelog: %w", err)
		}

		if err = c.storage.MarkLoadedWithVersion(processChangesCtx, 1); err != nil {
			return StorageMetadata{}, fmt.Errorf("marking loaded with version 1: %w", err)
		}

		if err = c.vfsClient.Remove(filePath); err != nil {
			return StorageMetadata{}, fmt.Errorf("cleaning first version: %w", err)
		}
		c.pendingMetadata.Delete(EncodePosition(1))
	}

	// in the first sync even when there are no changes: the database is still being opened then,
	// so nothing is reading the removed versions
	c.initialMaintenanceRun.Do(func() {
		if err := c.storage.Optimize(processChangesCtx, c.currentChangelog.LowVersion); err != nil {
			c.initialMaintenanceErr = fmt.Errorf("optimizing replay log: %w", err)
			return
		}
	})
	if c.initialMaintenanceErr != nil {
		return StorageMetadata{}, c.initialMaintenanceErr
	}

	if currentBlockVersion != c.currentChangelog.BlockVersion {
		blocks, err := c.storage.GetBlockFiles(processChangesCtx)
		if err != nil {
			return StorageMetadata{}, fmt.Errorf("loading block files: %w", err)
		}

		c.currentChangelog.Blocks = blocks
	}
	return c.currentChangelog, nil
}

type objectChange struct {
	version uint64
	mc      MetadataChange
}

func (c *Client) processChanges(ctx context.Context, versionsToDownload <-chan uint64) ([]objectChange, error) {
	if err := c.storage.MarkLoading(ctx); err != nil {
		return nil, fmt.Errorf("marking loading: %w", err)
	}

	pipelineG, pipelineCtx := errgroup.WithContext(ctx)

	var changeMu sync.Mutex
	changes := make([]objectChange, 0)

	// Download
	downloadOut := make(chan objectChange, pipelineChanBuffer)

	pipelineG.Go(func() error {
		defer close(downloadOut)

		return runStage(ctx, pipelineCtx, versionsToDownload, func(gCtx context.Context, version uint64) error {
			result, err := c.downloadChange(gCtx, version)
			if err != nil {
				return err
			}

			oc := objectChange{version: version, mc: *result}

			// the apply stage stops reading once the pipeline is cancelled
			select {
			case downloadOut <- oc:
			case <-gCtx.Done():
				return gCtx.Err()
			}

			changeMu.Lock()
			changes = append(changes, oc)
			changeMu.Unlock()
			return nil
		})
	})

	// Apply
	applyOut := make(chan objectChange, pipelineChanBuffer)

	pipelineG.Go(func() error {
		defer close(applyOut)

		return runStage(ctx, pipelineCtx, downloadOut, func(gCtx context.Context, oc objectChange) error {
			fullFilePath := c.vfsClient.Resolve(LogPath(oc.version))

			applyBlocks := oc.mc.CompactionType != nil

			if err := c.storage.Add(gCtx, fullFilePath, applyBlocks, oc.mc.HasVectors != nil); err != nil {
				return fmt.Errorf("adding log(%d): %w", oc.version, err)
			}

			c.pendingMetadata.Delete(EncodePosition(oc.version))

			// the clean stage stops reading once the pipeline is cancelled
			select {
			case applyOut <- oc:
			case <-gCtx.Done():
				return gCtx.Err()
			}
			return nil
		})
	})

	// Clean
	pipelineG.Go(func() error {
		return runStage(ctx, pipelineCtx, applyOut, func(_ context.Context, oc objectChange) error {
			return c.vfsClient.Remove(LogPath(oc.version))
		})
	})

	if err := pipelineG.Wait(); err != nil {
		return nil, fmt.Errorf("running pipeline: %w", err)
	}

	slices.SortFunc(changes, func(a, b objectChange) int {
		return cmp.Compare(a.version, b.version)
	})

	if len(changes) == 0 {
		if err := c.storage.MarkLoaded(ctx); err != nil {
			return nil, fmt.Errorf("marking loaded: %w", err)
		}
	} else {
		if err := c.storage.MarkLoadedWithVersion(ctx, changes[len(changes)-1].version); err != nil {
			return nil, fmt.Errorf("marking loaded: %w", err)
		}
	}

	return changes, nil
}

// runStage runs work for every item of in, at most ioconcurrency.Max at a time, until in is closed or ctx is done.
// The work gets a context cancelled with the pipeline.
func runStage[T any](ctx context.Context, pipelineCtx context.Context, in <-chan T, work func(ctx context.Context, item T) error) error {
	g, gCtx := errgroup.WithContext(pipelineCtx)
	g.SetLimit(ioconcurrency.Max)

	for {
		select {
		case <-ctx.Done():
			// wait for the started work, it can send on the channel of the next stage, which the caller closes on return
			_ = g.Wait()
			return ctx.Err()
		case item, open := <-in:
			if !open {
				return g.Wait()
			}

			g.Go(func() error {
				release := ioconcurrency.Limit()
				defer release()

				return work(gCtx, item)
			})
		}
	}
}

func IsSequential(nums []uint64) bool {
	for i := 1; i < len(nums); i++ {
		if nums[i] != nums[i-1]+1 {
			return false
		}
	}
	return true
}

func (c *Client) downloadChange(ctx context.Context, version uint64) (*MetadataChange, error) {
	filePath := LogPath(version)
	position := EncodePosition(version)

	exist, err := c.vfsClient.Exist(filePath)
	if err != nil {
		return nil, fmt.Errorf("checking if block file exists: %w", err)
	}

	if exist {
		if mc, ok := c.pendingMetadata.Load(position); ok {
			return &mc, nil
		}

		logObjectInfo, statErr := c.objectStorageClient.StatObject(ctx, filePath)
		if statErr != nil {
			return nil, fmt.Errorf("getting stat of %s: %w", filePath, statErr)
		}

		mc := ParseObjectMetadata(logObjectInfo.Metadata)

		if err = checksum.Verify(c.vfsClient.Resolve(filePath), *mc.Checksum); err == nil {
			c.pendingMetadata.Store(position, mc)

			c.rememberWriteTimestamp(version, logObjectInfo.LastModified)

			return &mc, nil
		}
	}

	logObject, err := c.objectStorageClient.GetObject(ctx, filePath)
	if err != nil {
		return nil, fmt.Errorf("downloading log file(%s): %w", filePath, err)
	}

	if err = errors.Join(c.vfsClient.Write(filePath, logObject.Body), logObject.Body.Close()); err != nil {
		return nil, fmt.Errorf("writing log file: %w", err)
	}

	mc := ParseObjectMetadata(logObject.Info.Metadata)

	if err = checksum.Verify(c.vfsClient.Resolve(filePath), *mc.Checksum); err != nil {
		return nil, fmt.Errorf("verifying downloaded log file(%s): %w", filePath, err)
	}
	c.pendingMetadata.Store(position, mc)

	c.rememberWriteTimestamp(version, logObject.Info.LastModified)

	return &mc, nil
}

func (c *Client) Set(ctx context.Context, compression bool,
	overrideVersion *uint64,
	kvSets []types.KVSet,
	metadataChange *MetadataChange,
	blockSet *types.BlockSet,
	skipCleanOnFail bool) (uint64, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	filename := uuid.NewString() + LogExtension

	tempPath := path.Join(Dir, filename)

	fullPath := c.vfsClient.Resolve(tempPath)

	var nextVersion uint64
	if overrideVersion != nil {
		nextVersion = *overrideVersion
	} else {
		nextVersion = c.GetLatestKnownVersion()
	}
	nextVersion += 1

	if metadataChange == nil {
		metadataChange = &MetadataChange{}
	}
	metadataChange.Version = &nextVersion

	if blockSet != nil {
		metadataChange.BlockVersion = &blockSet.Version
	}

	vectorsSize, err := writeLog(ctx, compression, fullPath, nextVersion, *metadataChange, kvSets, blockSet)
	if err != nil {
		return 0, fmt.Errorf("writing log: %w", err)
	}

	logChecksum, err := checksum.Generate(fullPath)
	if err != nil {
		return 0, fmt.Errorf("generating checksum for log file %s: %w", fullPath, err)
	}

	mc := MetadataChange{
		Checksum:                logChecksum,
		CompactionType:          metadataChange.CompactionType,
		ContentSize:             new(calculateContentSize(kvSets, blockSet) + uint64(vectorsSize)),
		LowVersion:              metadataChange.LowVersion,
		BlockVersion:            metadataChange.BlockVersion,
		ExpiredBefore:           metadataChange.ExpiredBefore,
		SettingsCompression:     metadataChange.SettingsCompression,
		SettingsBlockIndex:      metadataChange.SettingsBlockIndex,
		NextSettingsCompression: metadataChange.NextSettingsCompression,
		NextSettingsBlockIndex:  metadataChange.NextSettingsBlockIndex,
	}

	if vectorsSize != 0 {
		mc.HasVectors = new(true)
	}

	putOpts := objectstorage.PutObjectOptions{
		UseMultipart:  false,
		DisableResend: true,
		IfNoneMatch:   new("*"),
		UserMetadata:  mc.ToObject(),
		ContentType:   "application/vnd.sqlite3",
	}

	reader, err := c.vfsClient.Reader(tempPath)
	if err != nil {
		return 0, fmt.Errorf("opening reader for log file %s: %w", tempPath, err)
	}

	objectPath := LogPath(nextVersion)

	stat, err := c.vfsClient.Stat(tempPath)
	if err != nil {
		return 0, errors.Join(fmt.Errorf("getting stat for log file %s: %w", tempPath, err), reader.Close())
	}

	if err = c.objectStorageClient.PutObject(ctx, objectPath, reader, uint64(stat.Size()), putOpts); err != nil {
		if cErr := reader.Close(); cErr != nil {
			slog.ErrorContext(ctx, "err closing reader after failed upload",
				"objectPath", objectPath,
				"path", tempPath,
				"err", cErr)
		}

		if !skipCleanOnFail {
			if rErr := c.vfsClient.Remove(tempPath); rErr != nil {
				slog.ErrorContext(ctx, "err cleaning after failed upload",
					"objectPath", objectPath,
					"path", tempPath,
					"err", rErr)
			}
		}

		if errors.Is(err, objectstorage.ErrPreconditionFailed) {
			return 0, ErrConflict
		}
		return 0, fmt.Errorf("putting file %q: %w", filename, err)
	}
	c.lastSetVersion.Store(nextVersion)

	if err = reader.Close(); err != nil {
		return 0, fmt.Errorf("closing reader for log (%s): %w", objectPath, err)
	}

	// Windows does not allow replacing a file that is open. The log is already in the object storage, so a sync can be
	// downloading or applying it at the same path right now, and failing here would report a stored write as failed.
	// The log is not kept, the next sync downloads it
	if runtime.GOOS == "windows" {
		if err = c.vfsClient.Remove(tempPath); err != nil {
			// not fatal, it is removed by the periodic cleaning
			slog.ErrorContext(ctx, "err removing uploaded log",
				"path", tempPath,
				"err", err)
		}
		return nextVersion, nil
	}

	if err = c.vfsClient.Move(tempPath, objectPath); err != nil {
		return 0, fmt.Errorf("moving log file (%s): %w", tempPath, err)
	}

	c.pendingMetadata.Store(EncodePosition(nextVersion), mc)
	return nextVersion, nil
}

func calculateContentSize(kvSets []types.KVSet, blockSet *types.BlockSet) uint64 {
	size := 0

	for _, kvSet := range kvSets {
		size += len(kvSet.Keyspace)
		size += len(kvSet.Key)
		size += len(kvSet.Value)
		size += 8 // other fields
	}

	if blockSet != nil {
		for _, block := range blockSet.Blocks {
			size += len(block.Keyspace)
			size += len(block.Name)
			size += len(block.Checksum)
			size += len(block.Low)
			size += len(block.High)
			size += 8 // other fields
		}
	}

	if size == 0 {
		return 100
	}
	return uint64(size)
}

func (c *Client) CanSkipSync() bool {
	return c.nextSlowCheckup.Load() > fasttime.Now()
}

func (c *Client) GetLatestKnownVersion() uint64 {
	currentVersion := c.latestChangelogVersion.Load()
	if version := c.lastSetVersion.Load(); version > currentVersion {
		return version
	}
	return currentVersion
}

func (c *Client) Close() error {
	close(c.stopCh)
	<-c.done

	c.pendingWriteTimestampsPersister.Close()

	// wait for an in-flight sync (cancelled by stopCh) so the pending metadata no longer changes
	c.syncMu.Lock()
	persistErr := c.persistPendingMetadata()
	c.syncMu.Unlock()

	if err := c.storage.Close(); err != nil {
		return errors.Join(persistErr, fmt.Errorf("closing storage: %w", err))
	}
	if persistErr != nil {
		return fmt.Errorf("persisting pending metadata: %w", persistErr)
	}
	return nil
}

func (c *Client) CurrentSettings() DatabaseSettings {
	return *c.latestChangelogSettings.Load()
}

func (c *Client) Storage() *storage.Storage {
	c.syncMu.RLock()
	defer c.syncMu.RUnlock()

	return c.storage
}

func (c *Client) schedulePeriodicCleaning() {
	defer close(c.done)

	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()

	ctx, cancelFunc := stopchctx.For(c.stopCh)
	defer cancelFunc()

	invokeCh := make(chan struct{}, 1)
	invokeCh <- struct{}{}

	for {
		select {
		case <-ctx.Done():
			return
		case <-invokeCh:
			if err := c.cleanDir(); err != nil {
				slog.ErrorContext(ctx, "err cleaning dir",
					"err", err)
			}
		case <-ticker.C:
			invokeCh <- struct{}{}
		}
	}
}
