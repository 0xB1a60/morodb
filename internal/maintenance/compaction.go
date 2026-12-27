package maintenance

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/avast/retry-go/v5"
	"github.com/samber/lo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/ioconcurrency"
	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/maintenance/distributor"
	"github.com/0xB1a60/morodb/internal/maintenance/mergelog"
	"github.com/0xB1a60/morodb/internal/maintenance/writeblock"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/internal/slicegroup"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// compactionDir holds the work of a compaction until it is committed
const compactionDir = "compaction"

type CompactionConfig struct {
	MinSize   int64
	BlockSize int64
}

type CompactionResult struct {
	Skipped bool

	LogCount   uint64
	BlockCount uint64
}

func (c *Client) Compact(ctx context.Context, cfg CompactionConfig) (*CompactionResult, error) {
	ctx, span := c.tracer.Start(ctx, "Compact", trace.WithNewRoot())
	defer span.End()

	if err := c.vfsClient.Remove(compactionDir); err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("cleaning old compaction directory: %w", err))
	}

	sm, err := c.changelogClient.Sync()
	if err != nil {
		return nil, primitive.ReportSpan(span, err)
	}

	contentSize, err := c.changelogClient.GetEstimateContentSize(ctx, sm.LowVersion, sm.Version)
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("reading version sizes: %w", err))
	}

	settings := resolveTargetSettings(sm)

	if cfg.MinSize > contentSize && !settings.changed() {
		slog.DebugContext(ctx, "content size is too small, skipping",
			"want", cfg.MinSize,
			"got", contentSize)
		return &CompactionResult{
			Skipped: true,
		}, nil
	}

	ctx, lockerState, finishCompaction, err := c.lockerClient.StartMaintenance(ctx, locker.CompactionMaintenance)
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("acquiring compaction lock: %w", err))
	}
	defer finishCompaction()

	resetMaintenanceActive := c.metrics.setMaintenanceActive(locker.CompactionMaintenance)
	defer func() {
		resetMaintenanceActive()

		if removeErr := c.vfsClient.Remove(compactionDir); removeErr != nil {
			span.RecordError(removeErr)
			slog.ErrorContext(ctx, "err cleaning compaction directory",
				"err", removeErr)
		}
	}()

	// sync again under the lock: another instance may have compacted (and GC'd its old blocks) since the first sync,
	// building on that metadata would commit blocks derived from a block set that is gone
	sm, err = c.changelogClient.Sync()
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("syncing under the compaction lock: %w", err))
	}
	settings = resolveTargetSettings(sm)

	changelogFiles, err := c.changelogClient.FetchChangelogs(ctx, &sm.LowVersion)
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("fetching changelog files: %w", err))
	}

	logFilesForCompaction := determineCompactableChangelogs(sm, lockerState, changelogFiles)

	if len(logFilesForCompaction) == 0 && !settings.changed() {
		slog.DebugContext(ctx, "nothing to compact, skipping compaction")
		return &CompactionResult{Skipped: true}, nil
	}

	onlyPreviousCompaction := len(logFilesForCompaction) == 1 && logFilesForCompaction[0].Metadata.CompactionType != nil &&
		*logFilesForCompaction[0].Metadata.CompactionType == changelog.BlockCompactionType

	if onlyPreviousCompaction && !settings.changed() {
		slog.DebugContext(ctx, "no changes, skipping compaction")
		return &CompactionResult{Skipped: true}, nil
	}

	if err = c.blockClient.Sync(ctx, sm); err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("loading blocks: %w", err))
	}

	if err = c.vfsClient.Mkdir(compactionDir); err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("creating compaction directory: %w", err))
	}

	span.AddEvent("merge",
		trace.WithAttributes(attribute.Int("count", len(logFilesForCompaction))))
	slog.DebugContext(ctx, "compact block: merge",
		"count", len(logFilesForCompaction))

	expiredBefore := expiredBeforeForFreezes(lockerState, c.objectStorageClient.ServerTime())

	ml, err := mergelog.Build(ctx, c.tracer, c.vfsClient, c.changelogClient, compactionDir, logFilesForCompaction, expiredBefore)
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("building merge log: %w", err))
	}

	takenBlockNames := &primitive.SyncMap[string, struct{}]{}
	for _, blockFile := range sm.Blocks {
		takenBlockNames.Store(blockFile.Name, struct{}{})
	}

	blocksByKeyspace, unchangedBlocks, err := c.prepareBlocks(ctx, sm.Blocks, ml, settings.changed(), expiredBefore)
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("preparing the blocks to rewrite: %w", err))
	}
	// the distributor closes every block, this is for the ones left open by an error before it
	defer closeBlocks(ctx, blocksByKeyspace)

	if err = c.addBlocksForNewKeyspaces(ctx, ml, blocksByKeyspace, takenBlockNames); err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("adding blocks for new keyspaces: %w", err))
	}

	if err = mergeIntoBlocks(ctx, ml, blocksByKeyspace); err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("merging the log into blocks: %w", err))
	}

	if settings.compressionChanged {
		span.AddEvent("recompress")
		slog.DebugContext(ctx, "compact block: recompress")

		if err = recompress(ctx, blocksByKeyspace, settings.compression); err != nil {
			return nil, primitive.ReportSpan(span,
				fmt.Errorf("recompressing: %w", err))
		}
	}

	span.AddEvent("distribute")
	slog.DebugContext(ctx, "compact block: distribute")

	distributedBlocks, err := c.distribute(ctx, blocksByKeyspace, settings.blockIndex, cfg.BlockSize, takenBlockNames)
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("distributing blocks: %w", err))
	}

	span.AddEvent("commit")
	slog.DebugContext(ctx, "compact block: commit")

	newBlocks := slices.Concat(unchangedBlocks, distributedBlocks)
	slices.SortFunc(newBlocks, compareBlockFiles)

	// without logs (only a settings change) the low version is kept, it must never move back
	highestLogFileVersion := sm.LowVersion
	for _, compactableFile := range logFilesForCompaction {
		highestLogFileVersion = max(highestLogFileVersion, compactableFile.Version)
	}

	if err = c.commit(ctx, sm, settings, highestLogFileVersion, expiredBefore, newBlocks); err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("committing compaction: %w", err))
	}

	// Windows does not allow replacing a file that is open. The compaction is already committed, so a sync can be
	// downloading or reading the same blocks right now, and failing here would report a committed compaction as failed.
	// The blocks are not moved, the next sync downloads them
	if runtime.GOOS != "windows" {
		if err = c.moveIntoBlockDir(ctx, distributedBlocks); err != nil {
			return nil, primitive.ReportSpan(span,
				fmt.Errorf("moving compacted blocks into place: %w", err))
		}
	}

	return &CompactionResult{
		LogCount:   uint64(len(logFilesForCompaction)),
		BlockCount: uint64(len(newBlocks)),
	}, nil
}

// prepareBlocks copies the blocks to rewrite into the compaction directory and drops their expired keys. A block is
// rewritten when the log changes its keyspace, its keyspace holds expiring keys, or rewriteAll is set (a settings
// change); the other blocks are returned unchanged.
func (c *Client) prepareBlocks(ctx context.Context, blocks []storage.BlockFile, ml *mergelog.MergeLog, rewriteAll bool,
	expiredBefore time.Time) (map[string][]*writeblock.Block, []storage.BlockFile, error) {
	// keyspaces holding expiring keys are rewritten too, so their expired keys are dropped
	// even when the log has no changes for them
	changedKeyspaces := make(map[string]struct{}, len(ml.Keyspaces()))
	for _, keyspace := range ml.Keyspaces() {
		changedKeyspaces[keyspace] = struct{}{}
	}
	for _, blockFile := range blocks {
		if blockFile.ExpiringCount > 0 {
			changedKeyspaces[blockFile.Keyspace] = struct{}{}
		}
	}

	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(runtime.NumCPU())

	var mu sync.Mutex
	blocksByKeyspace := make(map[string][]*writeblock.Block, len(blocks))
	unchangedBlocks := make([]storage.BlockFile, 0)

	for _, blockFile := range blocks {
		if _, changed := changedKeyspaces[blockFile.Keyspace]; !rewriteAll && !changed {
			unchangedBlocks = append(unchangedBlocks, blockFile)
			continue
		}

		g.Go(func() error {
			release := ioconcurrency.Limit()
			defer release()

			oldPath := block.BasePath(blockFile.KeyspacePath, blockFile.Name) + block.FileExtension

			keyspaceDir := block.KeyspaceDir(blockFile.Keyspace)
			if err := c.vfsClient.Mkdir(path.Join(compactionDir, keyspaceDir)); err != nil {
				return fmt.Errorf("creating compaction directory of keyspace %s: %w", blockFile.Keyspace, err)
			}

			newPath := path.Join(compactionDir, keyspaceDir, blockFile.Name) + block.FileExtension

			if err := c.vfsClient.Copy(oldPath, newPath); err != nil {
				return fmt.Errorf("copying block: %w", err)
			}

			blockPath := c.vfsClient.Resolve(compactionDir, keyspaceDir, blockFile.Name) + block.FileExtension

			wb, err := writeblock.Load(gCtx, c.tracer, blockPath, &blockFile)
			if err != nil {
				return fmt.Errorf("loading write block: %w", err)
			}

			if err := wb.RemoveExpired(gCtx, expiredBefore); err != nil {
				wb.CloseDB(gCtx)
				return fmt.Errorf("removing expired keys from block: %w", err)
			}

			mu.Lock()
			blocksByKeyspace[blockFile.Keyspace] = append(blocksByKeyspace[blockFile.Keyspace], wb)
			mu.Unlock()
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		closeBlocks(ctx, blocksByKeyspace)
		return nil, nil, err
	}
	return blocksByKeyspace, unchangedBlocks, nil
}

func closeBlocks(ctx context.Context, blocksByKeyspace map[string][]*writeblock.Block) {
	for _, blocks := range blocksByKeyspace {
		for _, wb := range blocks {
			wb.CloseDB(ctx)
		}
	}
}

// addBlocksForNewKeyspaces adds an empty block for each keyspace the log has live keys for but no block yet
func (c *Client) addBlocksForNewKeyspaces(ctx context.Context, ml *mergelog.MergeLog, blocksByKeyspace map[string][]*writeblock.Block,
	takenBlockNames *primitive.SyncMap[string, struct{}]) error {
	for _, keyspace := range ml.Keyspaces() {
		if _, ok := blocksByKeyspace[keyspace]; ok {
			continue
		}

		hasLiveKeys, err := ml.HasLiveKeys(ctx, keyspace)
		if err != nil {
			return fmt.Errorf("checking the log for live keys of %s: %w", keyspace, err)
		}

		if !hasLiveKeys {
			continue
		}

		keyspaceDir := block.KeyspaceDir(keyspace)
		if err = c.vfsClient.Mkdir(path.Join(compactionDir, keyspaceDir)); err != nil {
			return fmt.Errorf("creating compaction directory of keyspace %s: %w", keyspace, err)
		}

		blockPath := c.vfsClient.Resolve(compactionDir, keyspaceDir, writeblock.NewName(takenBlockNames)) + block.FileExtension

		wb, err := writeblock.Load(ctx, c.tracer, blockPath, nil)
		if err != nil {
			return fmt.Errorf("loading write block: %w", err)
		}

		blocksByKeyspace[keyspace] = append(blocksByKeyspace[keyspace], wb)
	}
	return nil
}

// mergeIntoBlocks moves every change of the merge log into the blocks of its keyspace, then removes the merge log
func mergeIntoBlocks(ctx context.Context, ml *mergelog.MergeLog, blocksByKeyspace map[string][]*writeblock.Block) error {
	for _, blocks := range blocksByKeyspace {
		slices.SortFunc(blocks, writeblock.Compare)
	}

	for keyspace, blocks := range blocksByKeyspace {
		for _, wb := range blocks {
			if err := wb.Add(ctx, keyspace, ml); err != nil {
				return fmt.Errorf("adding to block: %w", err)
			}
		}

		lastBlock := blocks[len(blocks)-1]
		if err := lastBlock.AddAll(ctx, keyspace, ml); err != nil {
			return fmt.Errorf("adding the remaining changes to the last block: %w", err)
		}
	}

	if err := ml.VerifyEmpty(ctx); err != nil {
		return fmt.Errorf("verifying log empty: %w", err)
	}

	if err := ml.Remove(); err != nil {
		return fmt.Errorf("removing merge log: %w", err)
	}
	return nil
}

func recompress(ctx context.Context, blocksByKeyspace map[string][]*writeblock.Block, compression bool) error {
	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(runtime.NumCPU())
	for _, blocks := range blocksByKeyspace {
		for _, wb := range blocks {
			g.Go(func() error {
				release := ioconcurrency.Limit()
				defer release()

				if err := wb.SetCompression(gCtx, compression); err != nil {
					return fmt.Errorf("changing compression for block: %w", err)
				}
				return nil
			})
		}
	}
	return g.Wait()
}

// distribute splits the blocks of each keyspace into blocks of the configured size and uploads them
func (c *Client) distribute(ctx context.Context, blocksByKeyspace map[string][]*writeblock.Block, blockIndex bool, blockSize int64,
	takenBlockNames *primitive.SyncMap[string, struct{}]) ([]storage.BlockFile, error) {
	sg := slicegroup.New[storage.BlockFile](ctx, slicegroup.WithLimit(runtime.NumCPU()))
	for keyspace, blocks := range blocksByKeyspace {
		sg.GoMany(func(ctx context.Context) ([]storage.BlockFile, error) {
			blockFiles, err := distributor.New(distributor.Config{
				ObjectStorageClient: c.objectStorageClient,
				VFSClient:           c.vfsClient,
				Tracer:              c.tracer,
				Dir:                 compactionDir,
				Keyspace:            keyspace,
				BlockIndex:          blockIndex,
				BlockSize:           blockSize,
				TakenBlockNames:     takenBlockNames,
			}, blocks).Run(ctx)
			if err != nil {
				return nil, fmt.Errorf("distributing blocks of keyspace %s: %w", keyspace, err)
			}
			return blockFiles, nil
		})
	}
	return sg.Wait()
}

// commit writes the compaction changelog with the new block set, retrying on conflicts with other writers
func (c *Client) commit(ctx context.Context, sm changelog.StorageMetadata, settings targetSettings, lowVersion uint64,
	expiredBefore time.Time, newBlocks []storage.BlockFile) error {
	var nextSettingsCompression *changelog.BoolChange
	if settings.compressionChanged {
		nextSettingsCompression = &changelog.BoolChange{}
	}

	var nextSettingsBlockIndex *changelog.BoolChange
	if settings.blockIndexChanged {
		nextSettingsBlockIndex = &changelog.BoolChange{}
	}

	// the first attempt builds on the metadata synced under the lock, an attempt after a conflict syncs again
	isFirst := true
	return retry.New(putRetryOptions()...).Do(func() error {
		current := sm
		if !isFirst {
			latest, err := c.changelogClient.Sync()
			if err != nil {
				return retry.Unrecoverable(err)
			}
			current = latest
		}
		isFirst = false

		if !samePendingSetting(current.NextSettingsCompression, sm.NextSettingsCompression) ||
			!samePendingSetting(current.NextSettingsBlockIndex, sm.NextSettingsBlockIndex) {
			return retry.Unrecoverable(fmt.Errorf("settings changed during compaction"))
		}

		_, err := c.changelogClient.Set(ctx, settings.compression, &current.Version, nil, &changelog.MetadataChange{
			CompactionType:          new(changelog.BlockCompactionType),
			LowVersion:              &lowVersion,
			ExpiredBefore:           &expiredBefore,
			SettingsCompression:     &settings.compression,
			SettingsBlockIndex:      &settings.blockIndex,
			NextSettingsCompression: nextSettingsCompression,
			NextSettingsBlockIndex:  nextSettingsBlockIndex,
		}, &types.BlockSet{
			Version: current.BlockVersion + 1,
			Blocks:  toBlockFileSets(newBlocks),
		}, false)
		if err != nil {
			if errors.Is(err, changelog.ErrConflict) {
				return err
			}
			return retry.Unrecoverable(err)
		}
		return nil
	})
}

// moveIntoBlockDir moves the distributed blocks from the compaction directory into the block directory
func (c *Client) moveIntoBlockDir(ctx context.Context, distributedBlocks []storage.BlockFile) error {
	if err := c.vfsClient.Mkdir(block.Dir); err != nil {
		return fmt.Errorf("creating block directory: %w", err)
	}

	keyspaces := lo.UniqMap(distributedBlocks, func(item storage.BlockFile, _ int) string {
		return item.Keyspace
	})

	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(runtime.NumCPU())

	for _, keyspace := range keyspaces {
		g.Go(func() error {
			release := ioconcurrency.Limit()
			defer release()

			keyspaceDir := block.KeyspaceDir(keyspace)
			err := mergeMove(gCtx, c.vfsClient.Resolve(compactionDir, keyspaceDir), c.vfsClient.Resolve(block.Dir, keyspaceDir))
			if err != nil {
				return fmt.Errorf("moving blocks of keyspace %s: %w", keyspace, err)
			}
			return nil
		})
	}
	return g.Wait()
}

// targetSettings are the settings the compaction writes: the pending ones where a change is pending
type targetSettings struct {
	compression        bool
	blockIndex         bool
	compressionChanged bool
	blockIndexChanged  bool
}

func resolveTargetSettings(sm changelog.StorageMetadata) targetSettings {
	t := targetSettings{
		compression: sm.Settings.Compression,
		blockIndex:  sm.Settings.BlockIndex,
	}
	if sm.NextSettingsCompression != nil {
		t.compression = *sm.NextSettingsCompression
	}
	if sm.NextSettingsBlockIndex != nil {
		t.blockIndex = *sm.NextSettingsBlockIndex
	}
	t.compressionChanged = t.compression != sm.Settings.Compression
	t.blockIndexChanged = t.blockIndex != sm.Settings.BlockIndex
	return t
}

func (t targetSettings) changed() bool {
	return t.compressionChanged || t.blockIndexChanged
}

// compareBlockFiles orders blocks by keyspace, then by their key range
func compareBlockFiles(a, b storage.BlockFile) int {
	if compare := cmp.Compare(a.Keyspace, b.Keyspace); compare != 0 {
		return compare
	}
	if compare := cmp.Compare(a.Low, b.Low); compare != 0 {
		return compare
	}
	return cmp.Compare(a.High, b.High)
}

func samePendingSetting(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func toBlockFileSets(blocks []storage.BlockFile) []types.BlockFileSet {
	return lo.Map(blocks, func(item storage.BlockFile, _ int) types.BlockFileSet {
		return types.BlockFileSet{
			Keyspace:      item.Keyspace,
			Name:          item.Name,
			KeyspacePath:  item.KeyspacePath,
			Checksum:      item.Checksum,
			IndexChecksum: item.IndexChecksum,
			Count:         item.Count,
			ExpiringCount: item.ExpiringCount,
			Low:           item.Low,
			High:          item.High,
		}
	})
}

// the commit retries more aggressively than other writes, as losing it throws away all the work of the compaction
func putRetryOptions() []retry.Option {
	return []retry.Option{
		retry.Attempts(1_000),
		retry.Delay(100 * time.Millisecond),
		retry.MaxDelay(time.Second),
		retry.MaxJitter(time.Second),
		retry.LastErrorOnly(true),
		retry.DelayType(retry.FixedDelay), // predictability
	}
}

// mergeMove moves everything from src into dst, merging with the existing content of dst.
// A file already at dst is kept: the distributor gives every block a name no current block has,
// so such a file is the same block, downloaded by a sync that ran after the commit.
// src and the files that were not moved are left for the caller, which removes the whole compaction directory.
func mergeMove(ctx context.Context, src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return fmt.Errorf("reading %s: %w", src, err)
	}

	if err = os.MkdirAll(dst, 0755); err != nil {
		return fmt.Errorf("creating %s: %w", dst, err)
	}

	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())

		if entry.IsDir() {
			if err = mergeMove(ctx, srcPath, dstPath); err != nil {
				return err
			}
			continue
		}

		if _, err = os.Lstat(dstPath); err == nil {
			slog.DebugContext(ctx, "already exist, skipping",
				"dst", dstPath)
			continue
		}

		if err = os.Rename(srcPath, dstPath); err != nil {
			return fmt.Errorf("moving %s to %s: %w", srcPath, dstPath, err)
		}
	}
	return nil
}

// expiredBeforeForFreezes keeps the keys a held snapshot freeze still sees: a snapshot read checks expiration against
// the snapshot's server time, so only the keys that expired before the earliest frozen time can be dropped
func expiredBeforeForFreezes(l *locker.Locker, now time.Time) time.Time {
	expiredBefore := now
	for _, freeze := range l.SnapshotFreezes {
		if freeze.ServerTime.Before(expiredBefore) {
			expiredBefore = freeze.ServerTime
		}
	}
	return expiredBefore
}

// determineCompactableChangelogs returns the changelogs the compaction merges: the ones up to the lowest version a
// snapshot freeze or watcher still reads from. A compaction changelog replaces the changelogs at or below its
// LowVersion, so the ones before it that it covers are dropped.
func determineCompactableChangelogs(sm changelog.StorageMetadata, l *locker.Locker, changelogFiles []changelog.ChangelogObject) []changelog.ChangelogObject {
	compactUntilVersion := findLowestEligibleVersionForCompaction(sm, l)

	compactableFiles := make([]changelog.ChangelogObject, 0, len(changelogFiles))
	for _, changelogFile := range changelogFiles {
		if changelogFile.Version > compactUntilVersion {
			continue
		}

		if changelogFile.Metadata.CompactionType != nil {
			coveredUntil := *changelogFile.Metadata.LowVersion
			compactableFiles = slices.DeleteFunc(compactableFiles, func(f changelog.ChangelogObject) bool {
				return f.Version <= coveredUntil
			})
		}

		compactableFiles = append(compactableFiles, changelogFile)
	}

	return compactableFiles
}

// findLowestEligibleVersionForCompaction returns the highest version whose changelog may be compacted: the lowest
// version a snapshot freeze or watcher still reads from, or the latest version when none is held
func findLowestEligibleVersionForCompaction(sm changelog.StorageMetadata, l *locker.Locker) uint64 {
	heldVersions := make([]uint64, 0, len(l.SnapshotFreezes)+len(l.Watchers))
	for _, freeze := range l.SnapshotFreezes {
		heldVersions = append(heldVersions, freeze.Version)
	}
	for _, watcher := range l.Watchers {
		heldVersions = append(heldVersions, watcher.Version)
	}

	if len(heldVersions) == 0 {
		return sm.Version
	}
	return slices.Min(heldVersions)
}
