package morodb

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// corruptingStorage flips a bit in the downloaded objects of a directory on demand, the stored ones stay intact
type corruptingStorage struct {
	*memoryObjectStorage

	dir string

	corrupt atomic.Bool
}

func (c *corruptingStorage) GetObject(ctx context.Context, objectName string) (*objectstorage.ObjectWithBody, error) {
	object, err := c.memoryObjectStorage.GetObject(ctx, objectName)
	if err != nil || !c.corrupt.Load() || !strings.HasPrefix(objectName, c.dir+"/") {
		return object, err
	}

	// a copy, so the stored body is not changed
	body, err := io.ReadAll(object.Body)
	if err != nil {
		return nil, err
	}
	body[len(body)/2] ^= 1

	object.Body = io.NopCloser(bytes.NewReader(body))
	return object, nil
}

func openCorrupting(t *testing.T, objectStorage *corruptingStorage) *DatabaseImpl {
	t.Helper()

	db, err := Open(t.Context(), ObjectStorageConfig{},
		WithDataDirectory(t.TempDir()),
		WithPeriodicSyncer(PeriodicSyncerConfig{Enabled: false}),
		withCustomObjectStorageClient(objectStorage))
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, db.Close(context.Background()))
	})
	return db.(*DatabaseImpl)
}

func TestSync_RejectsCorruptedChangelogDownload(t *testing.T) {
	t.Parallel()

	objectStorage := &corruptingStorage{memoryObjectStorage: NewMemoryObjectStorage(false), dir: changelog.Dir}

	writer := openCorrupting(t, objectStorage)
	reader := openCorrupting(t, objectStorage)

	before, err := reader.changelogClient.Sync()
	require.NoError(t, err)

	value := toJson(t, map[string]any{"k": "v"})
	res, err := writer.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "key", Value: value},
	})
	require.NoError(t, err)

	objectStorage.corrupt.Store(true)

	// the second sync finds the corrupted file of the first one and must not use it either
	for range 2 {
		_, err = reader.changelogClient.Sync()
		require.ErrorContains(t, err, "checksum mismatch")
		require.Equal(t, before.Version, reader.changelogClient.GetLatestKnownVersion())
	}

	objectStorage.corrupt.Store(false)

	after, err := reader.changelogClient.Sync()
	require.NoError(t, err)
	require.Equal(t, res.Version, after.Version)

	kvs, err := reader.GetKVs(t.Context(), []types.KVGet{{Keyspace: "default", Key: "key"}})
	require.NoError(t, err)
	require.Len(t, kvs, 1)
	require.JSONEq(t, string(value), string(kvs[0].Value))
}

func TestSync_RejectsCorruptedBlockDownload(t *testing.T) {
	t.Parallel()

	objectStorage := &corruptingStorage{memoryObjectStorage: NewMemoryObjectStorage(false), dir: block.Dir}

	writer := openCorrupting(t, objectStorage)
	reader := openCorrupting(t, objectStorage)

	// big enough to be compacted
	value := toJson(t, map[string]any{"k": strings.Repeat("v", 200)})
	// the last changelog is kept after a compaction, so it must not be the one with the key
	for _, key := range []string{"key", "other"} {
		_, err := writer.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: key, Value: value},
		})
		require.NoError(t, err)
	}
	res, err := writer.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.False(t, res.Skipped)

	keys := []types.KVGet{{Keyspace: "default", Key: "key"}}

	objectStorage.corrupt.Store(true)

	// the second read finds the corrupted file of the first one and must not use it either
	for range 2 {
		_, err = reader.GetKVs(t.Context(), keys)
		require.ErrorContains(t, err, "checksum mismatch")
	}

	objectStorage.corrupt.Store(false)

	kvs, err := reader.GetKVs(t.Context(), keys)
	require.NoError(t, err)
	require.Len(t, kvs, 1)
	require.JSONEq(t, string(value), string(kvs[0].Value))
}
