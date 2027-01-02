package morodb

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bytedance/sonic"
	"github.com/google/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/maintenance"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
	"github.com/0xB1a60/morodb/pkg/morodb/writemarker"
)

func TestList_StartKey(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := make([]string, 0)
	for i := range 10 {
		keys = append(keys, fmt.Sprintf("%020d", i))
	}

	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "non-default",
			Key:      "000000001",
			Value: toJson(t, map[string]any{
				"count":           1,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "non-default",
			Key:      "000000002",
			Value: toJson(t, map[string]any{
				"count":           2,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[0],
			Value: toJson(t, map[string]any{
				"count":           1,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[1],
			Value: toJson(t, map[string]any{
				"embeded1":        2,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[2],
			Value: toJson(t, map[string]any{
				"embeded1":        3,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[3],
			Value: toJson(t, map[string]any{
				"embeded1":        4,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[4],
			Value: toJson(t, map[string]any{
				"embeded1":        5,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[5],
			Value: toJson(t, map[string]any{
				"embeded1":        6,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[6],
			Value: toJson(t, map[string]any{
				"embeded1":        7,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[7],
			Value: toJson(t, map[string]any{
				"embeded1":        8,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[8],
			Value: toJson(t, map[string]any{
				"embeded1":        9,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[9],
			Value: toJson(t, map[string]any{
				"embeded1":        10,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
	})
	require.NoError(t, err)
	require.EqualValues(t, 2, set.Version)

	count := 0
	for _, err = range firstDb.ListKVs(t.Context(), "default") {
		require.NoError(t, err)
		count++
	}
	require.Equal(t, 10, count)

	for i, key := range keys {
		count = 0
		for _, err = range firstDb.ListKVs(t.Context(), "default", WithListKVStartKey(key)) {
			require.NoError(t, err)
			count++
		}
		require.Equal(t, 9-i, count)
	}
}

func TestList_Version(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := make([]string, 0)
	for i := range 10 {
		keys = append(keys, fmt.Sprintf("%020d", i))
	}

	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "non-default",
			Key:      "000000001",
			Value: toJson(t, map[string]any{
				"count":           1,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "non-default",
			Key:      "000000002",
			Value: toJson(t, map[string]any{
				"count":           2,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[0],
			Value: toJson(t, map[string]any{
				"count":           1,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[1],
			Value: toJson(t, map[string]any{
				"embeded1":        2,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[2],
			Value: toJson(t, map[string]any{
				"embeded1":        3,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[3],
			Value: toJson(t, map[string]any{
				"embeded1":        4,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[4],
			Value: toJson(t, map[string]any{
				"embeded1":        5,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[5],
			Value: toJson(t, map[string]any{
				"embeded1":        6,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[6],
			Value: toJson(t, map[string]any{
				"embeded1":        7,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[7],
			Value: toJson(t, map[string]any{
				"embeded1":        8,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[8],
			Value: toJson(t, map[string]any{
				"embeded1":        9,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[9],
			Value: toJson(t, map[string]any{
				"embeded1":        10,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
	})
	require.NoError(t, err)
	require.EqualValues(t, 2, set.Version)

	count := 0
	for _, err = range firstDb.ListKVs(t.Context(), "default") {
		require.NoError(t, err)
		count++
	}
	require.Equal(t, 10, count)

	set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      "k1",
			Value: toJson(t, map[string]any{
				"count":           1,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      "k2",
			Value: toJson(t, map[string]any{
				"count":           2,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
	})
	require.NoError(t, err)
	require.EqualValues(t, 3, set.Version)

	count = 0
	for _, err = range firstDb.ListKVs(t.Context(), "default", WithListKVSnapshot(types.NewSnapshotRead(3, firstDb.objectStorageClient.ServerTime()))) {
		require.NoError(t, err)
		count++
	}
	require.Equal(t, 12, count)

	count = 0
	for _, err = range firstDb.ListKVs(t.Context(), "default", WithListKVSnapshot(types.NewSnapshotRead(2, firstDb.objectStorageClient.ServerTime()))) {
		require.NoError(t, err)
		count++
	}
	require.Equal(t, 10, count)
}

func TestList_JQF(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	f, err := jqf.Parse("count > 49")
	require.NoError(t, err)

	for i := range 100 {
		set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      changelog.EncodePosition(uint64(i)),
				Value: toJson(t, map[string]any{
					"count":           i,
					"another-field":   uuid.NewString(),
					"write_timestamp": writemarker.Timestamp(),
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, set)
	}

	count := 0
	for kv, err := range firstDb.ListKVs(t.Context(), "default", WithListKVValueFilter(*f)) {
		require.NoError(t, err)
		count++

		var rawValue map[string]any
		err = sonic.Unmarshal(kv.Value, &rawValue)
		require.NoError(t, err)

		require.Equal(t, changelog.DecodePosition(kv.Key), uint64(rawValue["count"].(float64)))
		require.GreaterOrEqual(t, rawValue["count"].(float64), float64(50))
	}
	require.Equal(t, 50, count)

	count = 0
	var lastKey string
	for kv, err := range firstDb.ListKVs(t.Context(), "default", WithListKVValueFilter(*f)) {
		require.NoError(t, err)
		require.EqualValues(t, changelog.DecodePosition(kv.Key), count+50)

		count++

		lastKey = kv.Key

		if count == 20 {
			break
		}
	}
	require.Equal(t, 20, count)

	count = 0
	for kv, err := range firstDb.ListKVs(t.Context(), "default",
		WithListKVValueFilter(*f), WithListKVStartKey(lastKey)) {
		require.NoError(t, err)
		require.EqualValues(t, changelog.DecodePosition(kv.Key), count+70)
		count++
	}
	require.Equal(t, 30, count)
}

func TestList_AfterCompact(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := make([]string, 0)
	for i := range 10 {
		keys = append(keys, fmt.Sprintf("%020d", i))
	}

	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "non-default",
			Key:      "000000001",
			Value: toJson(t, map[string]any{
				"count":           1,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "non-default",
			Key:      "000000002",
			Value: toJson(t, map[string]any{
				"count":           2,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[0],
			Value: toJson(t, map[string]any{
				"count":           1,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[1],
			Value: toJson(t, map[string]any{
				"embeded1":        2,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[2],
			Value: toJson(t, map[string]any{
				"embeded1":        3,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[3],
			Value: toJson(t, map[string]any{
				"embeded1":        4,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[4],
			Value: toJson(t, map[string]any{
				"embeded1":        5,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[5],
			Value: toJson(t, map[string]any{
				"embeded1":        6,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[6],
			Value: toJson(t, map[string]any{
				"embeded1":        7,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[7],
			Value: toJson(t, map[string]any{
				"embeded1":        8,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[8],
			Value: toJson(t, map[string]any{
				"embeded1":        9,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      keys[9],
			Value: toJson(t, map[string]any{
				"embeded1":        10,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
	})
	require.NoError(t, err)
	require.EqualValues(t, 2, set.Version)

	block, err := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.NotNil(t, block)

	count := 0
	for _, err = range firstDb.ListKVs(t.Context(), "default") {
		require.NoError(t, err)
		count++
	}
	require.Equal(t, 10, count)

	set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      "k1",
			Value: toJson(t, map[string]any{
				"count":           1,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
		{
			Keyspace: "default",
			Key:      "k2",
			Value: toJson(t, map[string]any{
				"count":           2,
				"another-field":   uuid.NewString(),
				"write_timestamp": writemarker.Timestamp(),
			}),
		},
	})
	require.NoError(t, err)
	require.EqualValues(t, 4, set.Version)

	count = 0
	for _, err = range firstDb.ListKVs(t.Context(), "default", WithListKVSnapshot(types.NewSnapshotRead(4, firstDb.objectStorageClient.ServerTime()))) {
		require.NoError(t, err)
		count++
	}
	require.Equal(t, 12, count)

	count = 0
	for _, err = range firstDb.ListKVs(t.Context(), "default", WithListKVSnapshot(types.NewSnapshotRead(3, firstDb.objectStorageClient.ServerTime()))) {
		require.NoError(t, err)
		count++
	}
	require.Equal(t, 10, count)
}

func TestList_Multiple(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	go func() {
		for range 10 {
			go func() {
				for {
					v, err := firstDb.SetKVs(t.Context(), []types.KVSet{
						{
							Keyspace: "default",
							Key:      uuid.NewString(),
							Value:    []byte(`{"key2":"value2"}`),
						},
					})
					if err != nil && (errors.Is(err, ErrClosed) || errors.Is(err, context.Canceled)) {
						return
					}
					if !assert.NoError(t, err) || !assert.NotNil(t, *v) {
						return
					}
					time.Sleep(100 * time.Millisecond)
				}
			}()
		}
	}()

	for range 20 {
		keyspace := "second"

		keys := make([]string, 0)
		for range 50 {
			key := uuid.NewString()
			keys = append(keys, key)

			v, err := firstDb.SetKVs(t.Context(), []types.KVSet{
				{
					Keyspace: keyspace,
					Key:      key,
					Value: toJson(t, map[string]any{
						"key1": "value1",
					}),
				},
			})
			require.NoError(t, err)
			require.NotNil(t, *v)
		}

		find := make([]string, 0, len(keys))
		for k, err := range firstDb.ListKVs(t.Context(), keyspace) {
			require.NoError(t, err)
			find = append(find, k.Key)
		}

		sort.Strings(keys)
		sort.Strings(find)

		require.Equal(t, keys, find)

		set, err := firstDb.SetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVSet {
			return types.KVSet{
				Keyspace:  keyspace,
				Key:       item,
				IsDeleted: true,
			}
		}))
		require.NoError(t, err)
		require.NotNil(t, *set)
	}

}

func TestList_CompactedAndDeleted(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := make([]string, 0, 10)
	for i := range 10 {
		key := changelog.EncodePosition(uint64(i + 200))
		keys = append(keys, key)

		version, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      key,
				Value: toJson(t, map[string]any{
					"k1": uuid.NewString(),
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, version)
	}

	bRes, err := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, bRes.LogCount)
	require.NotEqualValues(t, 0, bRes.BlockCount)
	require.False(t, bRes.Skipped)

	for i := range 100 {
		version, setErr := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace:  "default",
				Key:       changelog.EncodePosition(uint64(i + 10)),
				IsDeleted: true,
			},
		})
		require.NoError(t, setErr)
		require.NotNil(t, version)
	}

	for _, key := range keys {
		version, setErr := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace:  "default",
				Key:       key,
				IsDeleted: true,
			},
		})
		require.NoError(t, setErr)
		require.NotNil(t, version)
	}

	count := 0
	for _, err = range firstDb.ListKVs(t.Context(), "default") {
		require.NoError(t, err)
		count++
	}
	require.Equal(t, 0, count)
}

// failingStatStorage fails stats on demand, they are used to resolve the ttl of a key
type failingStatStorage struct {
	*memoryObjectStorage

	fail atomic.Bool
}

var errStat = fmt.Errorf("stat failed")

func (f *failingStatStorage) StatObject(ctx context.Context, objectName string) (*objectstorage.DetailedObjectInfo, error) {
	if f.fail.Load() {
		return nil, errStat
	}
	return f.memoryObjectStorage.StatObject(ctx, objectName)
}

func TestList_FilterWithIterationError(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("a log is downloaded after its write on Windows, which already gives its write timestamp, so there is no stat to fail")
	}

	objectStorage := &failingStatStorage{memoryObjectStorage: NewMemoryObjectStorage(false)}

	db, err := Open(t.Context(), ObjectStorageConfig{},
		WithDataDirectory(t.TempDir()), withCustomObjectStorageClient(objectStorage))
	require.NoError(t, err)
	defer func() {
		require.NoError(t, db.Close(context.Background()))
	}()

	// separate writes, so that resolving the ttl of each key needs its own stat
	for i := range 3 {
		_, err = db.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace:  "default",
				Key:       fmt.Sprintf("%020d", i),
				Value:     toJson(t, map[string]any{"count": i}),
				ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(3600))},
			},
		})
		require.NoError(t, err)
	}

	filter, err := jqf.Parse("count >= 0")
	require.NoError(t, err)

	count := 0
	var iterErr error
	for item, err := range db.ListKVs(t.Context(), "default", WithListKVValueFilter(*filter)) {
		if err != nil {
			require.Nil(t, item)
			iterErr = err
			break
		}

		count++
		objectStorage.fail.Store(true)
	}
	require.Equal(t, 1, count)
	require.ErrorIs(t, iterErr, errStat)
}

func TestList_MultipleBlocks(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	expected := make([]string, 0, 100)
	values := make([]types.KVSet, 0, 100)
	for i := range 100 {
		key := fmt.Sprintf("%03d", i)
		expected = append(expected, key)
		values = append(values, types.KVSet{
			Keyspace: "default",
			Key:      key,
			Value:    toJson(t, map[string]any{"id": uuid.NewString()}),
		})
	}
	_, err := firstDb.SetKVs(t.Context(), values)
	require.NoError(t, err)

	// the last changelog is kept after a compaction, so it must not be the one with the keys
	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "other", Key: "key", Value: toJson(t, map[string]any{"id": uuid.NewString()})},
	})
	require.NoError(t, err)

	// small blocks, so that the keyspace is split into many of them
	res, err := firstDb.maintenanceClient.Compact(t.Context(), maintenance.CompactionConfig{MinSize: 100, BlockSize: 1_000})
	require.NoError(t, err)
	// one of them is for the other keyspace
	require.Greater(t, res.BlockCount, uint64(2))

	// open without the local data, so that the keys are read only from the blocks
	firstDb.OpenNew()

	// the keys are there
	exist, err := firstDb.ExistKVs(t.Context(), lo.Map(expected, func(key string, _ int) types.KVGet {
		return types.KVGet{Keyspace: "default", Key: key}
	}))
	require.NoError(t, err)
	require.Len(t, exist, len(expected))

	actual := listKeys(t, firstDb)
	require.Equal(t, expected, actual)
}

func TestList_MultipleBlocks_StartKey(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := make([]string, 0, 100)
	values := make([]types.KVSet, 0, 100)
	for i := range 100 {
		key := fmt.Sprintf("%03d", i)
		keys = append(keys, key)
		values = append(values, types.KVSet{
			Keyspace: "default",
			Key:      key,
			Value:    toJson(t, map[string]any{"id": uuid.NewString()}),
		})
	}
	_, err := firstDb.SetKVs(t.Context(), values)
	require.NoError(t, err)

	// the last changelog is kept after a compaction, so it must not be the one with the keys
	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "other", Key: "key", Value: toJson(t, map[string]any{"id": uuid.NewString()})},
	})
	require.NoError(t, err)

	res, err := firstDb.maintenanceClient.Compact(t.Context(), maintenance.CompactionConfig{MinSize: 100, BlockSize: 1_000})
	require.NoError(t, err)
	require.Greater(t, res.BlockCount, uint64(2))

	firstDb.OpenNew()

	// every key is a start key once, so the last key of each block is one as well,
	// for which the block has no rows after the start key
	for i, startKey := range keys {
		actual := listKeys(t, firstDb, WithListKVStartKey(startKey))
		require.Equal(t, keys[i+1:], actual, "start key: %s", startKey)
	}

	// a start key between two keys
	actual := listKeys(t, firstDb, WithListKVStartKey("049a"))
	require.Equal(t, keys[50:], actual)
}

func TestList_MultipleBlocks_WithLogChanges(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	expected := make(map[string]string, 100)
	values := make([]types.KVSet, 0, 100)
	for i := range 100 {
		key := fmt.Sprintf("%03d", i)
		expected[key] = key
		values = append(values, types.KVSet{
			Keyspace: "default",
			Key:      key,
			Value:    toJson(t, map[string]any{"id": key}),
		})
	}
	_, err := firstDb.SetKVs(t.Context(), values)
	require.NoError(t, err)

	// the last changelog is kept after a compaction, so it must not be the one with the keys
	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "other", Key: "key", Value: toJson(t, map[string]any{"id": uuid.NewString()})},
	})
	require.NoError(t, err)

	res, err := firstDb.maintenanceClient.Compact(t.Context(), maintenance.CompactionConfig{MinSize: 100, BlockSize: 1_000})
	require.NoError(t, err)
	require.Greater(t, res.BlockCount, uint64(2))

	changes := make([]types.KVSet, 0)

	// a range wide enough to delete every key of at least one block
	for i := range 40 {
		key := fmt.Sprintf("%03d", i)
		changes = append(changes, types.KVSet{Keyspace: "default", Key: key, IsDeleted: true})
		delete(expected, key)
	}
	changes = append(changes, types.KVSet{Keyspace: "default", Key: "050", IsDeleted: true})
	delete(expected, "050")

	// updates of keys in the blocks
	for _, key := range []string{"040", "063", "099"} {
		changes = append(changes, types.KVSet{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"id": key + "-updated"})})
		expected[key] = key + "-updated"
	}

	// new keys between and after the block keys
	for _, key := range []string{"039a", "063a", "100"} {
		changes = append(changes, types.KVSet{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"id": key})})
		expected[key] = key
	}

	_, err = firstDb.SetKVs(t.Context(), changes)
	require.NoError(t, err)

	expectedKeys := lo.Keys(expected)
	sort.Strings(expectedKeys)

	actualKeys := make([]string, 0, len(expected))
	actual := make(map[string]string, len(expected))
	for kv, err := range firstDb.ListKVs(t.Context(), "default") {
		require.NoError(t, err)

		actualKeys = append(actualKeys, kv.Key)
		actual[kv.Key] = fromJson[map[string]any](t, kv.Value)["id"].(string)
	}
	require.Equal(t, expectedKeys, actualKeys)
	require.Equal(t, expected, actual)
}

// Values are read from a buffer that is reused by the next row, and the buffers of the values rejected by a filter
// are reused by the next values, neither can change a value that was already returned.
func TestList_ValuesStayValidAfterIteration(t *testing.T) {
	t.Parallel()

	for _, compression := range []bool{true, false} {
		t.Run(fmt.Sprintf("compression:%t", compression), func(t *testing.T) {
			t.Parallel()

			dbs := NewDatabases(t, 1)
			firstDb := dbs[0]

			// on by default, setting it to the current value is an error
			if !compression {
				_, err := firstDb.SetSettings(t.Context(), WithSettingCompression(false))
				require.NoError(t, err)
				requireCompact(t, firstDb, defaultCompactionConfig)
			}

			set := func(low int, high int, text string) {
				values := make([]types.KVSet, 0, high-low)
				for i := low; i < high; i++ {
					values = append(values, types.KVSet{
						Keyspace: "default",
						Key:      fmt.Sprintf("%03d", i),
						Value: toJson(t, map[string]any{
							"n":       i,
							"even":    i%2 == 0,
							"text":    strings.Repeat(text, 100+i),
							"written": writemarker.Timestamp(),
						}),
					})
				}
				_, setErr := firstDb.SetKVs(t.Context(), values)
				require.NoError(t, setErr)
			}

			// 0-39 only in the block, 40-59 in both, 60-99 only in the log
			set(0, 60, "block")
			requireCompact(t, firstDb, defaultCompactionConfig)
			set(40, 100, "log")

			f, err := jqf.Parse("even = true")
			require.NoError(t, err)

			for step, opts := range map[int][]ListKVOption{
				1: nil,
				2: {WithListKVValueFilter(*f)},
			} {
				kvs := make([]*types.KV, 0, 100)
				for kv, err := range firstDb.ListKVs(t.Context(), "default", opts...) {
					require.NoError(t, err)
					kvs = append(kvs, kv)
				}
				require.Len(t, kvs, 100/step)

				for idx, kv := range kvs {
					i := idx * step
					text := "block"
					if i >= 40 {
						text = "log"
					}

					require.Equal(t, "default", kv.Keyspace)
					require.Equal(t, fmt.Sprintf("%03d", i), kv.Key)

					value := fromJson[map[string]any](t, kv.Value)
					require.EqualValues(t, i, value["n"])
					require.Equal(t, strings.Repeat(text, 100+i), value["text"])
					require.True(t, isValidRFC3339(value["written"].(string)))
				}
			}
		})
	}
}

func TestList_CompactedAndPartiallyDeleted(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	for _, key := range []string{"a", "b", "c"} {
		_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"k": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	requireCompact(t, firstDb, defaultCompactionConfig)

	// not the first key of the block, so the delete in the log is ahead of the block
	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{{Keyspace: "default", Key: "b", IsDeleted: true}})
	require.NoError(t, err)

	kvs, err := firstDb.GetKVs(t.Context(), []types.KVGet{{Keyspace: "default", Key: "b"}})
	require.NoError(t, err)
	require.Empty(t, kvs)

	keys := listKeys(t, firstDb)
	require.Equal(t, []string{"a", "c"}, keys)
}

func TestList_ContextCancelledDuringIteration(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	const total = 100

	values := make([]types.KVSet, 0, total)
	for i := range total {
		values = append(values, types.KVSet{
			Keyspace: "default",
			Key:      fmt.Sprintf("%020d", i),
			Value:    toJson(t, map[string]any{"count": i}),
		})
	}
	_, err := firstDb.SetKVs(t.Context(), values)
	require.NoError(t, err)

	ctx, cancelFunc := context.WithCancel(t.Context())
	defer cancelFunc()

	count := 0
	var iterErr error
	for _, err := range firstDb.ListKVs(ctx, "default") {
		if err != nil {
			iterErr = err
			break
		}

		count++
		if count == 1 {
			cancelFunc()
			// the rows are closed in the background after the cancellation
			time.Sleep(200 * time.Millisecond)
		}
	}

	// without an error the partial result looks like a complete one
	require.Less(t, count, total)
	require.ErrorIs(t, iterErr, context.Canceled)
}

// The version pinned in the vtracker is released only by the returned iterator, so when creating the merge
// iterator fails (here: a cancelled context), the version stays pinned forever and the log can never be cleaned below it.
func TestList_ReleasesVersionWhenIteratorCannotBeCreated(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "key", Value: toJson(t, map[string]any{"k": uuid.NewString()})},
	})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	var iterErr error
	for _, err = range firstDb.ListKVs(ctx, "default") {
		iterErr = err
	}
	require.Error(t, iterErr)

	require.Empty(t, firstDb.vtrackerClient.GetAll(), "a failed list left its version pinned")
}

// ListKVs pins the version and opens the cursors before the iteration starts, they are released only when the
// iterator is ranged over. An iterator that is never ranged over (e.g. the caller returns early) leaks them.
func TestList_NotIteratedDoesNotPinVersion(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "key", Value: toJson(t, map[string]any{"k": uuid.NewString()})},
	})
	require.NoError(t, err)

	seq := firstDb.ListKVs(t.Context(), "default")
	require.NotNil(t, seq)

	require.Empty(t, firstDb.vtrackerClient.GetAll(), "an iterator that was never ranged over pinned a version")
}

// A quoted field name is matched literally, but names starting with "!", "{" or "@" reach gjson unescaped
// and are read as a static literal, a multipath or a modifier: `"!true"` resolves to the literal true.
func TestList_ValueFilter_FieldNamesWithGjsonSyntaxAreLiteral(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "bang", Value: []byte(`{"!true":"x"}`)},
		{Keyspace: "default", Key: "brace", Value: []byte(`{"{a}":1,"a":2}`)},
		{Keyspace: "default", Key: "at", Value: []byte(`{"@this":"y"}`)},
	})
	require.NoError(t, err)

	for expr, wantKey := range map[string]string{
		`"!true" = "x"`: "bang",
		`"{a}" = 1`:     "brace",
		`"@this" = "y"`: "at",
	} {
		f, err := jqf.Parse(expr)
		require.NoError(t, err)

		found := listKeys(t, firstDb, WithListKVValueFilter(*f))
		require.Equal(t, []string{wantKey}, found, "filter %s", expr)
	}
}

// [n] selects an array element, but it is rendered as a plain gjson path component,
// so it also matches an object field named "0".
func TestList_ValueFilter_IndexDoesNotMatchObjectField(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "array", Value: []byte(`{"items":["a"]}`)},
		{Keyspace: "default", Key: "object", Value: []byte(`{"items":{"0":"a"}}`)},
	})
	require.NoError(t, err)

	f, err := jqf.Parse(`items[0] = "a"`)
	require.NoError(t, err)

	found := listKeys(t, firstDb, WithListKVValueFilter(*f))
	require.Equal(t, []string{"array"}, found)
}

// Chained fan-out conditions are satisfied by any element each, possibly different ones (spec §10),
// yet the contradiction check treats them as a single value and rejects the filter.
func TestList_ValueFilter_ChainedFanOutConditionsOnDifferentElements(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "match", Value: []byte(`{"orders":[{"price":150,"name":"a"},{"price":5,"name":"b"}]}`)},
		{Keyspace: "default", Key: "other", Value: []byte(`{"orders":[{"price":50,"name":"c"}]}`)},
	})
	require.NoError(t, err)

	for _, expr := range []string{
		`orders[].price > 100 AND orders[].price < 10`,
		`orders[].name = "a" AND orders[].name = "b"`,
		`orders[].name = "a" AND orders[].name starts "b"`,
	} {
		f, err := jqf.Parse(expr)
		require.NoError(t, err, "filter %s", expr)

		found := listKeys(t, firstDb, WithListKVValueFilter(*f))
		require.Equal(t, []string{"match"}, found, "filter %s", expr)
	}
}

// A date-only bound is compared at day precision, so a datetime lower bound and a date-only upper bound
// on the same day leave the rest of that day; the range check compares raw instants and rejects it.
func TestList_ValueFilter_ChainedDateOnlyAndDateTimeBounds(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "afternoon", Value: []byte(`{"d":"2025-01-01T15:00:00Z"}`)},
		{Keyspace: "default", Key: "morning", Value: []byte(`{"d":"2025-01-01T09:00:00Z"}`)},
	})
	require.NoError(t, err)

	for _, expr := range []string{
		`d >= 2025-01-01T12:00:00Z AND d <= 2025-01-01`,
		`d = 2025-01-01 AND d > 2025-01-01T12:00:00Z`,
	} {
		f, err := jqf.Parse(expr)
		require.NoError(t, err, "filter %s", expr)

		found := listKeys(t, firstDb, WithListKVValueFilter(*f))
		require.Equal(t, []string{"afternoon"}, found, "filter %s", expr)
	}
}

// The magnitude check compares against float64(math.MaxInt64), which rounds up to 2^63, so a magnitude equal to it
// passes and the conversion to time.Duration overflows into a negative duration: `within` then never matches.
func TestList_ValueFilter_WithinAtMaximumDurationDoesNotOverflow(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "k", Value: toJson(t, map[string]any{"d": time.Now().UTC().Format(time.RFC3339)})},
	})
	require.NoError(t, err)

	f, err := jqf.Parse(`d within 9223372036.854775807 seconds`)
	if err != nil {
		// rejecting it as too large is fine as well
		return
	}

	found := listKeys(t, firstDb, WithListKVValueFilter(*f))
	require.Equal(t, []string{"k"}, found, "within parsed as %s", f.Root.Conditions[0].Value)
}

func TestList_CompactionAndReloadDuringList(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	writer, reader := dbs[0], dbs[1]

	bigValue := make(map[string]string, 525)
	for i := range 525 {
		bigValue[fmt.Sprintf("%040d", i)] = fmt.Sprintf("%040d", i)
	}
	compactionConfig := maintenance.CompactionConfig{
		MinSize:   defaultCompactionConfig.MinSize,
		BlockSize: 118_000,
	}

	const keyCount = 100
	for i := range keyCount {
		_, err := writer.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      fmt.Sprintf("%05d", i),
				Value:    toJson(t, bigValue),
			},
		})
		require.NoError(t, err)
	}

	requireCompact(t, writer, compactionConfig)

	sm := requireSync(t, writer)
	require.Greater(t, len(sm.Blocks), 1)

	next, stop := iter.Pull2(reader.ListKVs(t.Context(), "default"))
	defer stop()

	// only the first block is opened
	kv, err, ok := next()
	require.True(t, ok)
	require.NoError(t, err)
	require.NotNil(t, kv)
	count := 1

	// every block is rewritten by the next compaction
	bigValue["changed"] = uuid.NewString()
	for i := range keyCount {
		_, err = writer.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      fmt.Sprintf("%05d", i),
				Value:    toJson(t, bigValue),
			},
		})
		require.NoError(t, err)
	}

	requireCompact(t, writer, compactionConfig)

	// reloads the blocks of the reader
	got, err := reader.GetKVs(t.Context(), []types.KVGet{{Keyspace: "default", Key: "00000"}})
	require.NoError(t, err)
	require.Len(t, got, 1)

	for {
		kv, err, ok := next()
		if !ok {
			break
		}
		require.NoError(t, err)
		require.NotNil(t, kv)
		count++
	}
	require.Equal(t, keyCount, count)
}

func listKeys(t testing.TB, db *DatabaseTestImpl, opts ...ListKVOption) []string {
	t.Helper()

	keys := make([]string, 0)
	for kv, err := range db.ListKVs(t.Context(), "default", opts...) {
		require.NoError(t, err)
		keys = append(keys, kv.Key)
	}
	return keys
}

// the filter runs on the raw value of the cursor, which is valid only until the next row
func TestList_ValueFilter_KeepsReturnedValues(t *testing.T) {
	t.Parallel()

	for _, compressed := range []bool{true, false} {
		for _, compacted := range []bool{true, false} {
			t.Run(fmt.Sprintf("compression:%t,compacted:%t", compressed, compacted), func(t *testing.T) {
				t.Parallel()

				db := NewDatabases(t, 1)[0]

				if !compressed {
					_, err := db.SetSettings(t.Context(), WithSettingCompression(false))
					require.NoError(t, err)
					requireCompact(t, db, benchmarkBlockCompactionConfig)
					requireSync(t, db)
				}

				const count = 50
				want := make(map[string]string)
				sets := make([]types.KVSet, 0, count)
				for i := range count {
					// the odd ones are big enough to be compressed
					value := toJson(t, map[string]any{"count": i, "text": strings.Repeat(strconv.Itoa(i), 10+i%2*2_000)})
					key := fmt.Sprintf("%03d", i)
					sets = append(sets, types.KVSet{Keyspace: "default", Key: key, Value: value})
					if i%5 < 2 {
						want[key] = string(value)
					}
				}
				_, err := db.SetKVs(t.Context(), sets)
				require.NoError(t, err)

				if compacted {
					requireCompact(t, db, benchmarkBlockCompactionConfig)
				}

				var conditions []string
				for i := range count {
					if i%5 < 2 {
						conditions = append(conditions, fmt.Sprintf("count = %d", i))
					}
				}
				f, err := jqf.Parse(strings.Join(conditions, " OR "))
				require.NoError(t, err)

				// compared only after the iteration, when the cursors are closed
				items := make([]*types.KV, 0, len(want))
				for item, err := range db.ListKVs(t.Context(), "default", WithListKVValueFilter(*f)) {
					require.NoError(t, err)
					items = append(items, item)
				}

				got := make(map[string]string, len(items))
				for _, item := range items {
					got[item.Key] = string(item.Value)
				}
				require.Equal(t, want, got)
			})
		}
	}
}

func TestList_ValueFilter_SeesWriteTimestamp(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]

	// one is not compressed, the other one is
	for key, size := range map[string]int{"small": 10, "large": 5_000} {
		_, err := db.SetKVs(t.Context(), []types.KVSet{{
			Keyspace: "default",
			Key:      key,
			Value:    toJson(t, map[string]any{"at": writemarker.Timestamp(), "text": strings.Repeat("a", size)}),
		}})
		require.NoError(t, err)
	}

	for expr, want := range map[string][]string{
		"at > 2000-01-01": {"large", "small"},
		"at < 2000-01-01": nil,
	} {
		f, err := jqf.Parse(expr)
		require.NoError(t, err)
		require.ElementsMatch(t, want, listKeys(t, db, WithListKVValueFilter(*f)), "filter %s", expr)
	}
}

// a log row which does not match still replaces the block row of the key
func TestList_ValueFilter_LogRowHidesMatchingBlockRow(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]

	set := func(key string, count int) {
		_, err := db.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"count": count})},
		})
		require.NoError(t, err)
	}

	set("a", 1)
	set("b", 1)
	set("c", 2)
	requireCompact(t, db, maintenance.CompactionConfig{MinSize: 1, BlockSize: 1 << 30})
	set("a", 2)
	set("c", 1)

	f, err := jqf.Parse("count = 1")
	require.NoError(t, err)
	require.Equal(t, []string{"b", "c"}, listKeys(t, db, WithListKVValueFilter(*f)))
}
