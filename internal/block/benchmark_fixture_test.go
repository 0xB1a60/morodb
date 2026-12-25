package block_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"iter"
	"math/rand/v2"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/compression"
	"github.com/0xB1a60/morodb/internal/maintenance/distributor"
	"github.com/0xB1a60/morodb/internal/maintenance/mergelog"
	"github.com/0xB1a60/morodb/internal/maintenance/writeblock"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/internal/treeblock"
	"github.com/0xB1a60/morodb/internal/vfs"
	"github.com/0xB1a60/morodb/internal/vtracker"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

const (
	benchmarkKeyspace = "default"

	// benchmarkDataSize is the size of the values in a fixture before compression, for every value size,
	// so the cases differ only in how the same amount of data is split into keys
	benchmarkDataSize = 32 << 20

	// benchmarkWorkDir is the compaction directory, relative to the vfs
	benchmarkWorkDir = "compaction"

	// benchmarkSingleBlock is a block size no fixture reaches, it is the default of cmd/client
	benchmarkSingleBlock = 1 << 30
)

type benchmarkCase struct {
	name        string
	valueSize   int
	compression bool
}

// values below 1KB are never compressed, so 256B has only one case
var benchmarkReadCases = []benchmarkCase{
	{name: "256B", valueSize: 256},
	{name: "1KB/raw", valueSize: 1 << 10},
	{name: "1KB/compressed", valueSize: 1 << 10, compression: true},
	{name: "10KB/raw", valueSize: 10 << 10},
	{name: "10KB/compressed", valueSize: 10 << 10, compression: true},
	{name: "100KB/raw", valueSize: 100 << 10},
	{name: "100KB/compressed", valueSize: 100 << 10, compression: true},
	{name: "1MB/raw", valueSize: 1 << 20},
	{name: "1MB/compressed", valueSize: 1 << 20, compression: true},
}

var benchmarkWriteCases = []benchmarkCase{
	{name: "1KB/compressed", valueSize: 1 << 10, compression: true},
	{name: "100KB/compressed", valueSize: 100 << 10, compression: true},
}

type fixtureOptions struct {
	benchmarkCase

	// blockSize splits the data into blocks of that size, 0 keeps it in a single block
	blockSize int64

	// expireEvery sets an expiration on every n-th key, 0 sets none
	expireEvery int

	// tree writes the same data as a tree block too
	tree bool
}

// fixture is a compacted keyspace: its blocks are in the object storage and described by the metadata
type fixture struct {
	store *memoryStorage
	sm    changelog.StorageMetadata
	keys  []string

	// expiresAt of the expiring keys
	expiresAt time.Time

	// treePath is the tree block, only with the tree option
	treePath string
}

func benchmarkTracer() trace.Tracer {
	return tracenoop.NewTracerProvider().Tracer("")
}

func benchmarkKey(i int) string {
	return fmt.Sprintf("key%08d", i)
}

func benchmarkKeyCount(valueSize int) int {
	return benchmarkDataSize / valueSize
}

// benchmarkValue returns a JSON document of at least the size, the same one for the same seed
func benchmarkValue(size int, seed uint64) []byte {
	random := rand.New(rand.NewPCG(seed, 0))

	var sb strings.Builder
	sb.Grow(size + 128)
	sb.WriteString(`{"items":[`)
	for i := 0; sb.Len() < size; i++ {
		if i != 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"id":"%016x","name":"user %d","score":%d,"active":%t}`,
			random.Uint64(), random.IntN(10_000), random.IntN(100), random.IntN(2) == 0)
	}
	sb.WriteString(`]}`)
	return []byte(sb.String())
}

func newFixture(b *testing.B, opts fixtureOptions) *fixture {
	b.Helper()

	f := &fixture{
		store:     &memoryStorage{objects: map[string]memoryObject{}},
		expiresAt: time.Now().Add(time.Hour).UTC().Truncate(time.Second),
	}

	sets := make([]types.KVSet, benchmarkKeyCount(opts.valueSize))
	for i := range sets {
		sets[i] = types.KVSet{
			Keyspace: benchmarkKeyspace,
			Key:      benchmarkKey(i),
			Value:    benchmarkValue(opts.valueSize, uint64(i)),
		}
		if opts.expireEvery != 0 && i%opts.expireEvery == 0 {
			sets[i].ExpiresAt = &expiremarker.ExpireMarker{Time: &f.expiresAt}
		}
		f.keys = append(f.keys, sets[i].Key)

		// a value too small to be compressed would silently turn a compressed case into a raw one
		if opts.compression {
			require.NotEqual(b, compression.None, compression.CalculateType(sets[i].Value))
		}
	}

	vfsClient := newVFS(b)
	ml := newMergeLog(b, vfsClient, sets, opts.compression, time.Now())

	if opts.tree {
		// before the SQLite block is filled, as that empties the merge log
		outputs, err := treeblock.Compact(b.Context(), compactOptions(b, ml, nil))
		require.NoError(b, err)
		require.Len(b, outputs, 1)
		f.treePath = outputs[0].Path
	}

	wb := loadWriteBlock(b, vfsClient, "new", nil)
	defer wb.CloseDB(b.Context())
	require.NoError(b, wb.AddAll(b.Context(), benchmarkKeyspace, ml))
	require.NoError(b, ml.VerifyEmpty(b.Context()))

	blockSize := opts.blockSize
	if blockSize == 0 {
		blockSize = benchmarkSingleBlock
	}

	blocks, err := distributor.New(distributorConfig(vfsClient, f.store, blockSize), []*writeblock.Block{wb}).Run(b.Context())
	require.NoError(b, err)
	require.NotEmpty(b, blocks)
	if opts.blockSize == 0 {
		require.Len(b, blocks, 1)
	}

	f.sm = changelog.StorageMetadata{
		Version:      1,
		LowVersion:   1,
		BlockVersion: 1,
		Blocks:       blocks,
		Settings: changelog.DatabaseSettings{
			Compression: opts.compression,
			BlockIndex:  true,
		},
	}
	return f
}

func newVFS(b testing.TB) vfs.Client {
	b.Helper()

	vfsClient, err := vfs.New(b.TempDir())
	require.NoError(b, err)
	require.NoError(b, vfsClient.Mkdir(path.Join(benchmarkWorkDir, block.KeyspaceDir(benchmarkKeyspace))))
	return vfsClient
}

func newChangelogClient(b testing.TB, vfsClient vfs.Client) *changelog.Client {
	b.Helper()

	tracker := vtracker.New()
	b.Cleanup(tracker.Close)

	client, err := changelog.New(b.Context(), metricnoop.NewMeterProvider(), vfsClient,
		&memoryStorage{objects: map[string]memoryObject{}}, tracker, changelog.Config{MaintenanceInterval: time.Hour})
	require.NoError(b, err)
	b.Cleanup(func() {
		require.NoError(b, client.Close())
	})

	_, err = client.Sync()
	require.NoError(b, err)
	return client
}

// newMergeLog writes the sets as one changelog and builds the merge log a compaction would build from it
func newMergeLog(b testing.TB, vfsClient vfs.Client, sets []types.KVSet, compression bool, expiredBefore time.Time) *mergelog.MergeLog {
	b.Helper()

	client := newChangelogClient(b, vfsClient)
	version, err := client.Set(b.Context(), compression, nil, sets, nil, nil, false)
	require.NoError(b, err)
	_, err = client.Sync()
	require.NoError(b, err)

	ml, err := mergelog.Build(b.Context(), benchmarkTracer(), vfsClient, client, benchmarkWorkDir,
		[]changelog.ChangelogObject{{Version: version}}, expiredBefore)
	require.NoError(b, err)
	return ml
}

// compactOptions compacts the merge log into the blocks, writing a single block into a directory of its own
func compactOptions(b testing.TB, ml *mergelog.MergeLog, blocks []string) treeblock.CompactOptions {
	b.Helper()

	dir := b.TempDir()
	count := 0
	return treeblock.CompactOptions{
		Keyspace:     benchmarkKeyspace,
		Blocks:       blocks,
		MergeLogPath: ml.Path(),
		BlockSize:    benchmarkSingleBlock,
		NewPath: func() string {
			count++
			return filepath.Join(dir, strconv.Itoa(count)+block.FileExtension)
		},
	}
}

// treeCompression returns the same setting for a tree block, nil keeps the values as they are
func treeCompression(enabled *bool) treeblock.Compression {
	switch {
	case enabled == nil:
		return treeblock.CompressionKeep
	case *enabled:
		return treeblock.CompressionMinLZ
	}
	return treeblock.CompressionNone
}

func distributorConfig(vfsClient vfs.Client, store objectstorage.Client, blockSize int64) distributor.Config {
	return distributor.Config{
		ObjectStorageClient: store,
		VFSClient:           vfsClient,
		Tracer:              benchmarkTracer(),
		Dir:                 benchmarkWorkDir,
		Keyspace:            benchmarkKeyspace,
		BlockIndex:          true,
		BlockSize:           blockSize,
		TakenBlockNames:     &primitive.SyncMap[string, struct{}]{},
	}
}

// workPath is the path of a block in the compaction directory, relative to the vfs and without an extension
func workPath(name string) string {
	return path.Join(benchmarkWorkDir, block.KeyspaceDir(benchmarkKeyspace), name)
}

func loadWriteBlock(b testing.TB, vfsClient vfs.Client, name string, previous *storage.BlockFile) *writeblock.Block {
	b.Helper()

	wb, err := writeblock.Load(b.Context(), benchmarkTracer(), vfsClient.Resolve(workPath(name)+block.FileExtension), previous)
	require.NoError(b, err)
	return wb
}

// newClient returns a client that already downloaded the blocks
func (f *fixture) newClient(b *testing.B) *block.Client {
	b.Helper()

	client, err := block.New(newVFS(b), f.store, metricnoop.NewMeterProvider(), 100, f.sm)
	require.NoError(b, err)
	b.Cleanup(client.Close)
	require.NoError(b, client.Sync(b.Context(), f.sm))
	return client
}

// restoreBlock writes the untouched block into the compaction directory, as a compaction does before changing it
func (f *fixture) restoreBlock(b *testing.B, vfsClient vfs.Client) storage.BlockFile {
	b.Helper()

	blockFile := f.sm.Blocks[0]
	object, err := f.store.GetObject(b.Context(), block.BasePath(blockFile.KeyspacePath, blockFile.Name)+block.FileExtension)
	require.NoError(b, err)

	// a compaction always writes new files, overwriting one makes ext4 flush it to the disk
	filePath := workPath(blockFile.Name) + block.FileExtension
	require.NoError(b, vfsClient.Remove(filePath))
	require.NoError(b, vfsClient.Write(filePath, object.Body))
	return blockFile
}

func (f *fixture) gets(keyCount int) []types.KVGet {
	step := len(f.keys) / keyCount
	return lo.Times(keyCount, func(i int) types.KVGet {
		return types.KVGet{Keyspace: benchmarkKeyspace, Key: f.keys[i*step]}
	})
}

type memoryObject struct {
	content  []byte
	metadata map[string]string
	storedAt time.Time
}

// memoryStorage is an object storage without a network, so only the local cost of an operation is measured
type memoryStorage struct {
	mu      sync.Mutex
	objects map[string]memoryObject

	// discard reads the uploads without keeping them, for benchmarks that upload on every iteration
	discard bool
}

func (m *memoryStorage) Server() objectstorage.ServerInfo {
	return objectstorage.ServerInfo{}
}

func (m *memoryStorage) ServerTime() time.Time {
	return time.Now().UTC()
}

func (m *memoryStorage) CreateBucket(context.Context) error {
	return nil
}

func (m *memoryStorage) ListObjects(_ context.Context, opts objectstorage.ListObjectsOptions) iter.Seq2[*objectstorage.ObjectInfo, error] {
	m.mu.Lock()
	defer m.mu.Unlock()

	var infos []*objectstorage.ObjectInfo
	for key, object := range m.objects {
		if (opts.Prefix != nil && !strings.HasPrefix(key, *opts.Prefix)) || (opts.StartAfter != nil && key <= *opts.StartAfter) {
			continue
		}
		infos = append(infos, &objectstorage.ObjectInfo{Key: key, LastModified: object.storedAt})
	}
	slices.SortFunc(infos, func(a, b *objectstorage.ObjectInfo) int {
		return strings.Compare(a.Key, b.Key)
	})

	return func(yield func(*objectstorage.ObjectInfo, error) bool) {
		for _, info := range infos {
			if !yield(info, nil) {
				return
			}
		}
	}
}

func (m *memoryStorage) StatObject(ctx context.Context, objectName string) (*objectstorage.DetailedObjectInfo, error) {
	object, err := m.GetObject(ctx, objectName)
	if err != nil {
		return nil, err
	}
	return &object.Info, nil
}

func (m *memoryStorage) GetObject(_ context.Context, objectName string) (*objectstorage.ObjectWithBody, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	object, ok := m.objects[objectName]
	if !ok {
		return nil, objectstorage.ErrNoSuchKey
	}
	return &objectstorage.ObjectWithBody{
		Body: io.NopCloser(bytes.NewReader(object.content)),
		Info: objectstorage.DetailedObjectInfo{
			Key:          objectName,
			Size:         int64(len(object.content)),
			LastModified: object.storedAt,
			Metadata:     object.metadata,
		},
	}, nil
}

func (m *memoryStorage) PutObject(_ context.Context, objectName string, reader io.ReadSeeker, _ uint64, opts objectstorage.PutObjectOptions) error {
	if m.discard {
		_, err := io.Copy(io.Discard, reader)
		return err
	}

	content, err := io.ReadAll(reader)
	if err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.objects[objectName]; ok && opts.IfNoneMatch != nil {
		return objectstorage.ErrPreconditionFailed
	}
	m.objects[objectName] = memoryObject{
		content:  content,
		metadata: opts.UserMetadata,
		storedAt: time.Now().UTC(),
	}
	return nil
}

func (m *memoryStorage) RemoveObjects(_ context.Context, objectNames []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, objectName := range objectNames {
		delete(m.objects, objectName)
	}
	return nil
}

func keysName(keyCount int) string {
	return "keys=" + strconv.Itoa(keyCount)
}
