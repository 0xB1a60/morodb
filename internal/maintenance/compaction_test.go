package maintenance

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/maintenance/membudget"
	"github.com/0xB1a60/morodb/internal/maintenance/writeblock"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/internal/vfs"
)

// a sync can download a block of the committed compaction before the compaction moves its own copy
func TestMergeMove_KeepsFilesAlreadyAtDestination(t *testing.T) {
	t.Parallel()

	src := filepath.Join(t.TempDir(), "src")
	dst := filepath.Join(t.TempDir(), "dst")
	require.NoError(t, os.MkdirAll(src, 0755))
	require.NoError(t, os.MkdirAll(dst, 0755))

	write := func(dir string, name string, content string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0600))
	}
	requireContent := func(name string, content string) {
		got, err := os.ReadFile(filepath.Join(dst, name))
		require.NoError(t, err)
		require.Equal(t, content, string(got))
	}

	write(src, "downloaded.block", "compacted")
	write(dst, "downloaded.block", "downloaded")
	write(src, "new.block", "compacted")

	require.NoError(t, mergeMove(t.Context(), src, dst))

	requireContent("downloaded.block", "downloaded")
	requireContent("new.block", "compacted")
}

func TestFindHighestCompactableVersion(t *testing.T) {
	t.Parallel()

	sm := changelog.StorageMetadata{LowVersion: 5, Version: 10}

	tests := map[string]struct {
		freezes  []uint64
		watchers []uint64
		want     uint64
	}{
		"nothing held":                  {want: 10},
		"freeze":                        {freezes: []uint64{7}, want: 7},
		"watcher":                       {watchers: []uint64{8}, want: 8},
		"lowest of all":                 {freezes: []uint64{9, 8}, watchers: []uint64{7, 9}, want: 7},
		"held at the latest version":    {freezes: []uint64{10}, want: 10},
		"held at the low version":       {freezes: []uint64{5}, want: 5},
		"freeze below the low version":  {freezes: []uint64{2}, want: 5},
		"watcher below the low version": {watchers: []uint64{1}, freezes: []uint64{9}, want: 5},
		"held after the synced version": {watchers: []uint64{12}, want: 10},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := &locker.Locker{
				SnapshotFreezes: make(map[string]locker.SnapshotFreeze),
				Watchers:        make(map[string]locker.Watcher),
			}
			for i, version := range tt.freezes {
				l.SnapshotFreezes[strconv.Itoa(i)] = locker.SnapshotFreeze{Version: version}
			}
			for i, version := range tt.watchers {
				l.Watchers[strconv.Itoa(i)] = locker.Watcher{Version: version}
			}

			require.Equal(t, tt.want, findHighestCompactableVersion(sm, l))
		})
	}
}

// uploadStorage only takes uploads, and counts how many run at the same time
type uploadStorage struct {
	objectstorage.Client

	onPut func(ctx context.Context) error

	running    atomic.Int64
	maxRunning atomic.Int64
	uploads    atomic.Int64
}

func (s *uploadStorage) PutObject(ctx context.Context, _ string, reader io.ReadSeeker, _ uint64, _ objectstorage.PutObjectOptions) error {
	running := s.running.Add(1)
	defer s.running.Add(-1)
	if running > s.maxRunning.Load() {
		s.maxRunning.Store(running)
	}
	s.uploads.Add(1)

	if s.onPut != nil {
		return s.onPut(ctx)
	}
	_, err := io.Copy(io.Discard, reader)
	return err
}

// newCompactionBlocks returns a client and a block of the given number of keys for each keyspace
func newCompactionBlocks(t *testing.T, storage *uploadStorage, keyspaces int, keys int) (*Client, map[string][]*writeblock.Block) {
	t.Helper()

	vfsClient, err := vfs.New(t.TempDir())
	require.NoError(t, err)
	c := &Client{
		objectStorageClient: storage,
		vfsClient:           vfsClient,
		tracer:              noop.NewTracerProvider().Tracer(""),
	}

	value := []byte(`{"k":"` + strings.Repeat("a", 2_000) + `"}`)
	blocksByKeyspace := make(map[string][]*writeblock.Block, keyspaces)
	t.Cleanup(func() { closeBlocks(context.Background(), blocksByKeyspace) })
	for i := range keyspaces {
		keyspace := fmt.Sprintf("keyspace-%d", i)
		dir := path.Join(compactionDir, block.KeyspaceDir(keyspace))
		require.NoError(t, vfsClient.Mkdir(dir))
		blockPath := vfsClient.Resolve(dir, "first") + block.FileExtension

		// creates the table
		wb, err := writeblock.Load(t.Context(), c.tracer, blockPath, nil)
		require.NoError(t, err)
		wb.CloseDB(t.Context())

		db, err := sql.Open("sqlite3", blockPath)
		require.NoError(t, err)
		_, err = db.ExecContext(t.Context(), `WITH RECURSIVE keys(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM keys WHERE i < ?)
INSERT INTO kvs (key, value, version) SELECT printf('%05d', i), ?, i FROM keys`, keys, value)
		require.NoError(t, err)
		require.NoError(t, db.Close())

		wb, err = writeblock.Load(t.Context(), c.tracer, blockPath, nil)
		require.NoError(t, err)
		blocksByKeyspace[keyspace] = append(blocksByKeyspace[keyspace], wb)
	}
	return c, blocksByKeyspace
}

// requireAllGivenBack fails when a part of the budget is still taken
func requireAllGivenBack(t *testing.T, budget *membudget.Budget, size int64) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, budget.Do(ctx, size, func() error { return nil }))
}

// every task costs more than the budget, so they all wait for each other while holding the slots of their groups. There
// are more keyspaces, and blocks in each of them, than slots
func TestDistribute_ManyBlocksShareBudget(t *testing.T) {
	t.Parallel()

	storage := &uploadStorage{}
	keyspaces := runtime.NumCPU() + 2
	c, blocksByKeyspace := newCompactionBlocks(t, storage, keyspaces, 10*(runtime.NumCPU()+4))
	budget := membudget.New(1)

	// both ways, so the values are the big ones again
	require.NoError(t, recompress(t.Context(), budget, blocksByKeyspace, true))
	require.NoError(t, recompress(t.Context(), budget, blocksByKeyspace, false))

	blockFiles, err := c.distribute(t.Context(), budget, blocksByKeyspace, true, 20_000, &primitive.SyncMap[string, struct{}]{})
	require.NoError(t, err)
	require.Greater(t, len(blockFiles), keyspaces*runtime.NumCPU())

	// a block and its index
	require.EqualValues(t, 2*len(blockFiles), storage.uploads.Load())
	require.EqualValues(t, 1, storage.maxRunning.Load())
	requireAllGivenBack(t, budget, 1)
}

func TestDistribute_FailureGivesBackBudget(t *testing.T) {
	t.Parallel()

	t.Run("upload error", func(t *testing.T) {
		t.Parallel()

		storage := &uploadStorage{onPut: func(context.Context) error { return io.ErrUnexpectedEOF }}
		c, blocksByKeyspace := newCompactionBlocks(t, storage, 4, 50)
		budget := membudget.New(1)

		_, err := c.distribute(t.Context(), budget, blocksByKeyspace, true, 20_000, &primitive.SyncMap[string, struct{}]{})
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		requireAllGivenBack(t, budget, 1)
	})

	t.Run("cancelled", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		// the others are waiting for the budget, or will, when the first upload cancels them
		storage := &uploadStorage{onPut: func(ctx context.Context) error {
			cancel()
			<-ctx.Done()
			return ctx.Err()
		}}
		c, blocksByKeyspace := newCompactionBlocks(t, storage, 4, 50)
		budget := membudget.New(1)

		_, err := c.distribute(ctx, budget, blocksByKeyspace, true, 20_000, &primitive.SyncMap[string, struct{}]{})
		require.ErrorIs(t, err, context.Canceled)
		require.EqualValues(t, 1, storage.uploads.Load())
		requireAllGivenBack(t, budget, 1)
	})
}
