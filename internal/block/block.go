package block

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cespare/xxhash/v2"
	"github.com/samber/lo"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/checksum"
	"github.com/0xB1a60/morodb/internal/ioconcurrency"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/slicegroup"
	"github.com/0xB1a60/morodb/internal/vector"
	"github.com/0xB1a60/morodb/internal/vfs"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

const (
	Dir = "blocks"

	FileExtension      = ".block"
	IndexFileExtension = FileExtension + "idx"

	// retiredBit marks a retired version in blockVersion.state, the bits below it count the readers
	retiredBit int64 = 1 << 62
)

type Client struct {
	objectStorageClient objectstorage.Client

	vfsClient vfs.Client

	metrics *metrics

	onDemandLoader *onDemandLoader

	// mu guards current, readers hold it only while acquiring the version
	current *blockVersion
	mu      sync.RWMutex

	// currentVersion mirrors current.version, so Sync returns without taking mu when the blocks are up to date
	currentVersion atomic.Uint64

	// filesMu guards files, key is the block base path
	files   map[string]*blockFiles
	filesMu sync.Mutex
}

type blockVersion struct {
	version uint64

	// key is keyspace
	blocks map[string][]*ReadBlock

	// the retired bit and the count of the readers in one atomic
	state atomic.Int64
}

type blockFiles struct {
	basePath string

	// the number of block versions using the files
	refs int64
}

func New(vfsClient vfs.Client, objectStorageClient objectstorage.Client, metricProvider metric.MeterProvider,
	blockOpenAllowed uint32, sm changelog.StorageMetadata) (*Client, error) {
	m, err := newMetrics(metricProvider)
	if err != nil {
		log.Panicf("BUG: creating metrics: %v", err)
	}

	if err = vfsClient.Mkdir(Dir); err != nil {
		return nil, fmt.Errorf("creating dir: %w", err)
	}

	client := &Client{
		objectStorageClient: objectStorageClient,
		vfsClient:           vfsClient,
		metrics:             m,
		onDemandLoader:      newOnDemandLoader(blockOpenAllowed),
		current: &blockVersion{
			blocks: make(map[string][]*ReadBlock),
		},
		files: make(map[string]*blockFiles),
	}

	if err = client.cleanLocalUnlinked(sm); err != nil {
		return nil, fmt.Errorf("cleaning local unlinked: %w", err)
	}
	return client, nil
}

func (c *Client) retire(version *blockVersion) {
	previous := version.state.Or(retiredBit)
	if previous&retiredBit != 0 {
		log.Panic("BUG: block version retired twice")
	}

	if previous == 0 {
		c.releaseVersionFiles(version)
	}
}

func (c *Client) release(version *blockVersion) {
	if version.state.Add(-1) == retiredBit {
		c.releaseVersionFiles(version)
	}
}

func (c *Client) releaseVersionFiles(version *blockVersion) {
	for _, readBlocks := range version.blocks {
		for _, readBlock := range readBlocks {
			c.releaseFiles(readBlock.files)
		}
	}
}

func (c *Client) acquireFiles(basePath string) *blockFiles {
	c.filesMu.Lock()
	defer c.filesMu.Unlock()

	files, ok := c.files[basePath]
	if !ok {
		files = &blockFiles{
			basePath: basePath,
		}
		c.files[basePath] = files
	}
	files.refs++
	return files
}

func (c *Client) releaseFiles(files *blockFiles) {
	c.filesMu.Lock()
	defer c.filesMu.Unlock()

	files.refs--
	if files.refs != 0 {
		return
	}
	delete(c.files, files.basePath)

	// a reader of a retired version can open the block again after Sync purged the loader,
	// close it before removing the file, Windows does not allow removing a file that is open
	c.onDemandLoader.Remove(c.vfsClient.Resolve(files.basePath) + FileExtension)

	if err := c.vfsClient.Remove(files.basePath + FileExtension); err != nil {
		slog.Error("err removing block",
			"path", files.basePath,
			"err", err)
	}

	if err := c.vfsClient.Remove(files.basePath + IndexFileExtension); err != nil {
		slog.Error("err removing block idx",
			"path", files.basePath,
			"err", err)
	}
}

func (c *Client) Sync(ctx context.Context, sm changelog.StorageMetadata) error {
	current := c.currentVersion.Load()
	if current > sm.BlockVersion {
		log.Panicf("BUG: block version %d is older than the loaded block version %d", sm.BlockVersion, current)
	}
	if current == sm.BlockVersion {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	// another Sync may have loaded the version while this one waited for mu
	if c.current.version > sm.BlockVersion {
		log.Panicf("BUG: block version %d is older than the loaded block version %d", sm.BlockVersion, c.current.version)
	}
	if c.current.version == sm.BlockVersion {
		return nil
	}

	// a block left unchanged by a compaction keeps its name, the new version shares its files
	acquiredFiles := make([]*blockFiles, len(sm.Blocks))
	for i, blockFile := range sm.Blocks {
		acquiredFiles[i] = c.acquireFiles(BasePath(blockFile.KeyspacePath, blockFile.Name))
	}

	newVersion := &blockVersion{
		version: sm.BlockVersion,
		blocks:  make(map[string][]*ReadBlock, len(sm.Blocks)),
	}
	var newVersionMu sync.Mutex

	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(ioconcurrency.Max)

	for i, blockFile := range sm.Blocks {
		g.Go(func() error {
			release := ioconcurrency.Limit()
			defer release()

			basePath := BasePath(blockFile.KeyspacePath, blockFile.Name)

			if err := c.vfsClient.Mkdir(path.Dir(basePath)); err != nil {
				return fmt.Errorf("creating dir: %w", err)
			}

			if err := c.ensureLocal(gCtx, basePath+FileExtension, blockFile.Checksum); err != nil {
				return fmt.Errorf("fetching block: %w", err)
			}

			if sm.Settings.BlockIndex {
				if err := c.ensureLocal(gCtx, basePath+IndexFileExtension, *blockFile.IndexChecksum); err != nil {
					return fmt.Errorf("fetching block index: %w", err)
				}
			}

			readBlock, err := c.loadReadBlock(acquiredFiles[i], blockFile, sm.BlockVersion, sm.Settings.BlockIndex)
			if err != nil {
				return fmt.Errorf("loading read block: %w", err)
			}

			newVersionMu.Lock()
			newVersion.blocks[blockFile.Keyspace] = append(newVersion.blocks[blockFile.Keyspace], readBlock)
			newVersionMu.Unlock()
			return nil
		})
	}

	err := g.Wait()

	c.onDemandLoader.Purge()

	if err != nil {
		for _, files := range acquiredFiles {
			c.releaseFiles(files)
		}
		return err
	}

	for _, blocks := range newVersion.blocks {
		slices.SortFunc(blocks, func(a, b *ReadBlock) int {
			return cmp.Compare(a.Low, b.Low)
		})
	}

	oldVersion := c.current
	c.current = newVersion
	c.currentVersion.Store(newVersion.version)
	c.retire(oldVersion)

	c.metrics.setBlockMetrics(blockMetric{
		Version: newVersion.version,
		Blocks:  sm.Blocks,
	})
	return nil
}

// ensureLocal keeps a valid local copy of the file, it downloads the file when it is missing or corrupted
func (c *Client) ensureLocal(ctx context.Context, filePath string, expectedChecksum string) error {
	exist, err := c.vfsClient.Exist(filePath)
	if err != nil {
		return fmt.Errorf("checking if file exists: %w", err)
	}
	if exist {
		err = checksum.Verify(c.vfsClient.Resolve(filePath), expectedChecksum)
		if err == nil {
			return nil
		}
		slog.DebugContext(ctx, "local file is corrupted, re-downloading",
			"err", err,
			"filePath", filePath)
	}

	object, err := c.objectStorageClient.GetObject(ctx, filePath)
	if err != nil {
		return fmt.Errorf("downloading file: %w", err)
	}

	writeErr := c.vfsClient.Write(filePath, object.Body)
	closeErr := object.Body.Close()
	if writeErr != nil {
		return fmt.Errorf("writing file: %w", writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("closing file: %w", closeErr)
	}

	if err = checksum.Verify(c.vfsClient.Resolve(filePath), expectedChecksum); err != nil {
		return fmt.Errorf("verifying downloaded file(%s): %w", filePath, err)
	}
	return nil
}

func (c *Client) Get(ctx context.Context, sm changelog.StorageMetadata, serverTime time.Time, searchKeys []types.KVGet) ([]types.KV, error) {
	readBlocks, release, err := c.acquireBlocks(ctx, sm)
	if err != nil {
		return nil, err
	}
	defer release()

	locations := findKeysLocation(readBlocks, searchKeys)
	return readLocations(ctx, locations, func(ctx context.Context, keyspace string, idx int, keys []string) ([]types.KV, error) {
		found, err := readBlocks[keyspace][idx].Get(ctx, keys)
		if err != nil {
			return nil, fmt.Errorf("getting from (%s): %w",
				strings.Join(keys, ", "), err)
		}

		kvs := make([]types.KV, 0, len(found))
		for _, kv := range found {
			expiresAt, alive := resolveExpiry(kv.ExpiresAt, serverTime)
			if !alive {
				continue
			}

			kvs = append(kvs, types.KV{
				Keyspace:  keyspace,
				Key:       kv.Key,
				Value:     kv.Value,
				Version:   kv.Version,
				ExpiresAt: expiresAt,
			})
		}
		return kvs, nil
	})
}

// GetVectors returns the vectors of the documents that have any
func (c *Client) GetVectors(ctx context.Context, sm changelog.StorageMetadata, searchKeys []types.KVGet) (map[types.KVGet]vector.ByPath, error) {
	readBlocks, release, err := c.acquireBlocks(ctx, sm)
	if err != nil {
		return nil, err
	}
	defer release()

	locations := findKeysLocation(readBlocks, searchKeys)
	entries, err := readLocations(ctx, locations, func(ctx context.Context, keyspace string, idx int, keys []string) ([]lo.Entry[types.KVGet, vector.ByPath], error) {
		found, readErr := readBlocks[keyspace][idx].GetVectors(ctx, keys)
		if readErr != nil {
			return nil, fmt.Errorf("getting vectors of (%s): %w",
				strings.Join(keys, ", "), readErr)
		}
		return lo.Entries(lo.MapKeys(found, func(_ vector.ByPath, key string) types.KVGet {
			return types.KVGet{Keyspace: keyspace, Key: key}
		})), nil
	})
	if err != nil {
		return nil, err
	}
	return lo.FromEntries(entries), nil
}

func (c *Client) Exist(ctx context.Context, sm changelog.StorageMetadata, serverTime time.Time, searchKeys []types.KVGet) ([]types.KeyVersioned, error) {
	readBlocks, release, err := c.acquireBlocks(ctx, sm)
	if err != nil {
		return nil, err
	}
	defer release()

	locations := findKeysLocation(readBlocks, searchKeys)
	return readLocations(ctx, locations, func(ctx context.Context, keyspace string, idx int, keys []string) ([]types.KeyVersioned, error) {
		found, err := readBlocks[keyspace][idx].Exist(ctx, keys)
		if err != nil {
			return nil, fmt.Errorf("checking existence in (%s): %w",
				strings.Join(keys, ", "), err)
		}

		kvs := make([]types.KeyVersioned, 0, len(found))
		for _, v := range found {
			expiresAt, alive := resolveExpiry(v.ExpiresAt, serverTime)
			if !alive {
				continue
			}

			kvs = append(kvs, types.KeyVersioned{
				Keyspace:  keyspace,
				Key:       v.Key,
				Version:   v.Version,
				ExpiresAt: expiresAt,
			})
		}
		return kvs, nil
	})
}

// readLocations calls read for every block holding searched keys, concurrently when there is more than one block
func readLocations[T any](ctx context.Context, locations map[string]map[int][]string,
	read func(ctx context.Context, keyspace string, idx int, keys []string) ([]T, error)) ([]T, error) {
	if keyspace, idx, keys, ok := singleLocation(locations); ok {
		releaseIO := ioconcurrency.Limit()
		defer releaseIO()
		return read(ctx, keyspace, idx, keys)
	}

	sg := slicegroup.New[T](ctx)
	for keyspace, idxKeyMapping := range locations {
		for idx, keys := range idxKeyMapping {
			sg.GoMany(func(ctx context.Context) ([]T, error) {
				return read(ctx, keyspace, idx, keys)
			})
		}
	}
	return sg.Wait()
}

// resolveExpiry turns the stored expiry into a time, alive is false when the key has already expired at serverTime
func resolveExpiry(expiresAt *string, serverTime time.Time) (*time.Time, bool) {
	if expiresAt == nil {
		return nil, true
	}

	resolved := expiremarker.ResolveTime(*expiresAt)
	if serverTime.After(resolved) {
		return nil, false
	}
	return &resolved, true
}

func singleLocation(locations map[string]map[int][]string) (string, int, []string, bool) {
	if len(locations) != 1 {
		return "", 0, nil, false
	}

	for keyspace, idxKeyMapping := range locations {
		if len(idxKeyMapping) != 1 {
			return "", 0, nil, false
		}
		for idx, keys := range idxKeyMapping {
			return keyspace, idx, keys, true
		}
	}
	return "", 0, nil, false
}

func findKeysLocation(blocks map[string][]*ReadBlock, keys []types.KVGet) map[string]map[int][]string {
	result := make(map[string]map[int][]string)
	for _, key := range keys {
		readBlocks, ok := blocks[key.Keyspace]
		if !ok {
			continue
		}

		idx := sort.Search(len(readBlocks), func(i int) bool {
			return readBlocks[i].Low > key.Key
		}) - 1

		if idx >= 0 && key.Key <= readBlocks[idx].High &&
			(readBlocks[idx].binaryFilter == nil || readBlocks[idx].binaryFilter.Contains(xxhash.Sum64String(key.Key))) {
			if result[key.Keyspace] == nil {
				result[key.Keyspace] = make(map[int][]string)
			}

			result[key.Keyspace][idx] = append(result[key.Keyspace][idx], key.Key)
		}
	}
	return result
}

func (c *Client) ReadBlocks(ctx context.Context, sm changelog.StorageMetadata, keyspace string) ([]*ReadBlock, func(), error) {
	readBlocks, release, err := c.acquireBlocks(ctx, sm)
	if err != nil {
		return nil, nil, err
	}
	return readBlocks[keyspace], release, nil
}

func (c *Client) acquireBlocks(ctx context.Context, sm changelog.StorageMetadata) (map[string][]*ReadBlock, func(), error) {
	if err := c.Sync(ctx, sm); err != nil {
		return nil, nil, fmt.Errorf("syncing blocks: %w", err)
	}

	c.mu.RLock()
	version := c.current
	version.state.Add(1)
	c.mu.RUnlock()

	return version.blocks, sync.OnceFunc(func() {
		c.release(version)
	}), nil
}

func (c *Client) cleanLocalUnlinked(sm changelog.StorageMetadata) error {
	files, err := c.vfsClient.ListFiles(Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("listing blocks directory: %w", err)
	}

	for _, blockFile := range sm.Blocks {
		basePath := BasePath(blockFile.KeyspacePath, blockFile.Name)
		delete(files, basePath+FileExtension)
		delete(files, basePath+IndexFileExtension)
	}

	for file := range files {
		slog.Debug("cleaning unlinked",
			"file", file)
		if err = c.vfsClient.Remove(file); err != nil {
			return fmt.Errorf("removing file %q: %w", file, err)
		}
	}

	if err = c.removeEmptyDirectories(); err != nil {
		return fmt.Errorf("removing empty directories: %w", err)
	}
	return nil
}

func (c *Client) removeEmptyDirectories() error {
	root := c.vfsClient.Resolve(Dir)

	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("reading directory: %w", err)
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		subPath := filepath.Join(root, entry.Name())

		sub, err := os.ReadDir(subPath)
		if err != nil {
			return fmt.Errorf("reading directory: %w", err)
		}
		if len(sub) == 0 {
			if err = os.RemoveAll(subPath); err != nil {
				return fmt.Errorf("removing directory: %w", err)
			}
		}
	}
	return nil
}

func (c *Client) Close() {
	c.onDemandLoader.Purge()
}
