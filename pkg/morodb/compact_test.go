package morodb

import (
	"bytes"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bytedance/sonic"
	"github.com/google/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/maintenance"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/vfs"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
	"github.com/0xB1a60/morodb/pkg/morodb/writemarker"
)

// the maintenance lock is shared by the instances: while one holds it, the others cannot compact or collect
func TestCompact_Multiple(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)

	for _, db := range dbs {
		for range 100 {
			version, err := db.SetKVs(t.Context(), []types.KVSet{
				{
					Keyspace: "default",
					Key:      uuid.NewString(),
					Value: toJson(t, map[string]any{
						"k1": uuid.NewString(),
					}),
				},
			})
			require.NoError(t, err)
			require.NotNil(t, version)
		}
	}

	// compact, held by the first instance instead of relying on two compactions overlapping
	_, _, finish, err := dbs[0].lockerClient.StartMaintenance(t.Context(), locker.CompactionMaintenance)
	require.NoError(t, err)

	_, err = dbs[1].maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.ErrorContains(t, err, locker.ErrMaintenanceAlreadyRunning.Error())
	finish()

	requireCompact(t, dbs[0], defaultCompactionConfig)

	// garbage collect
	_, _, finish, err = dbs[0].lockerClient.StartMaintenance(t.Context(), locker.GarbageCollectionMaintenance)
	require.NoError(t, err)

	_, err = dbs[1].maintenanceClient.GarbageCollect(t.Context(), true)
	require.ErrorContains(t, err, locker.ErrMaintenanceAlreadyRunning.Error())
	finish()

	requireGarbageCollect(t, dbs[0])
}

// a keyspace with expiring keys in its blocks is rewritten even when the log has no changes for it,
// so its expired keys are dropped from the blocks
func TestCompact_DropsExpiredKeysOfKeyspaceWithoutChanges(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "expiring",
			Key:       "expired",
			Value:     toJson(t, map[string]any{"k": uuid.NewString()}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(ttlSeconds(3))},
		},
		{Keyspace: "expiring", Key: "live", Value: toJson(t, map[string]any{"k": uuid.NewString()})},
	})
	require.NoError(t, err)

	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "other", Key: "a", Value: toJson(t, map[string]any{"k": uuid.NewString()})},
	})
	require.NoError(t, err)

	requireCompact(t, firstDb, defaultCompactionConfig)

	sleepUntilExpired(3)

	// the next compaction only has changes for the other keyspace
	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "other", Key: "b", Value: toJson(t, map[string]any{"k": uuid.NewString()})},
	})
	require.NoError(t, err)

	requireCompact(t, firstDb, defaultCompactionConfig)

	sm := requireSync(t, firstDb)

	expiringBlocks := lo.Filter(sm.Blocks, func(item storage.BlockFile, _ int) bool {
		return item.Keyspace == "expiring"
	})
	require.Len(t, expiringBlocks, 1)
	require.EqualValues(t, 1, expiringBlocks[0].Count)
	require.EqualValues(t, 0, expiringBlocks[0].ExpiringCount)
}

func TestCompactAll(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	firstKeyspace := "first"
	secondKeyspace := "second"
	thirdKeyspace := "third"
	kvGets := make([]types.KVGet, 0, 30)
	for i := range 31 {
		key := uuid.NewString()

		keyspace := firstKeyspace
		if i == 30 {
			keyspace = thirdKeyspace
		} else if i > 15 {
			keyspace = secondKeyspace
		}
		kvGets = append(kvGets, types.KVGet{
			Keyspace: keyspace,
			Key:      key,
		})

		version, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: keyspace,
				Key:      key,
				Value: toJson(t, map[string]any{
					"k1": uuid.NewString(),
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, version)
	}

	get, err := firstDb.GetKVs(t.Context(), kvGets)
	require.NoError(t, err)
	require.Len(t, get, len(kvGets))

	res, err := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, res.LogCount)
	require.NotEqualValues(t, 0, res.BlockCount)
	require.False(t, res.Skipped)

	get, err = firstDb.GetKVs(t.Context(), kvGets)
	require.NoError(t, err)
	require.Len(t, get, len(kvGets))

	version, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  kvGets[0].Keyspace,
			Key:       kvGets[0].Key,
			IsDeleted: true,
		},
		{
			Keyspace:  "random-keyspace",
			Key:       kvGets[0].Key,
			IsDeleted: true,
		},
		{
			Keyspace:  kvGets[30].Keyspace,
			Key:       kvGets[30].Key,
			IsDeleted: true,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, version)

	get, err = firstDb.GetKVs(t.Context(), kvGets)
	require.NoError(t, err)
	require.Len(t, get, len(kvGets)-2)

	for _, kv := range get {
		require.NotEqual(t, kv.Key, kvGets[0].Key)
	}

	exists, err := firstDb.ExistKVs(t.Context(), kvGets)
	require.NoError(t, err)
	require.Len(t, exists, len(kvGets)-2)

	for _, kv := range exists {
		require.NotEqual(t, kv.Key, kvGets[0].Key)
	}

	res, err = firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, res.LogCount)
	require.NotEqualValues(t, 0, res.BlockCount)
	require.False(t, res.Skipped)

	get, err = firstDb.GetKVs(t.Context(), kvGets)
	require.NoError(t, err)
	require.Len(t, get, len(kvGets)-2)

	for _, kv := range get {
		require.NotEqual(t, kv.Key, kvGets[0].Key)
		require.NotEqual(t, kv.Key, kvGets[30].Key)
	}

	exists, err = firstDb.ExistKVs(t.Context(), kvGets)
	require.NoError(t, err)
	require.Len(t, exists, len(kvGets)-2)

	for _, kv := range exists {
		require.NotEqual(t, kv.Key, kvGets[0].Key)
		require.NotEqual(t, kv.Key, kvGets[30].Key)
	}

	beforeM := requireSync(t, firstDb)
	require.Len(t, beforeM.Blocks, 2)
	require.True(t, beforeM.Settings.Compression)
	require.True(t, beforeM.Settings.BlockIndex)
}

func TestCompactBlock_ListDeleted(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	key := uuid.NewString()

	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      key,
			Value: toJson(t, map[string]any{
				"k1": uuid.NewString(),
				"k2": uuid.NewString(),
			}),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)

	res := requireCompact(t, firstDb, defaultCompactionConfig)
	require.NotEqualValues(t, 0, res.LogCount)
	require.NotEqualValues(t, 0, res.BlockCount)

	exist, err := firstDb.ExistKVs(t.Context(), []types.KVGet{
		{
			Keyspace: "default",
			Key:      key,
		},
	})
	require.NoError(t, err)
	require.NotEmpty(t, exist)

	set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "default",
			Key:       key,
			IsDeleted: true,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)

	exist, err = firstDb.ExistKVs(t.Context(), []types.KVGet{
		{
			Keyspace: "default",
			Key:      key,
		},
	})
	require.NoError(t, err)
	require.Empty(t, exist)

	list := firstDb.ListKVs(t.Context(), "default")

	count := 0
	for kv, err := range list {
		count++
		require.NoError(t, err)
		require.NotNil(t, kv)
	}
	require.Equal(t, 0, count)
}

func TestCompactBlock_OnlyChangedKeyspaces(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "first",
			Key:      uuid.NewString(),
			Value: toJson(t, map[string]string{
				"k1": uuid.NewString(),
			}),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)

	set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "second",
			Key:      uuid.NewString(),
			Value: toJson(t, map[string]string{
				"k1": uuid.NewString(),
			}),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)

	for range 100 {
		set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "third",
				Key:      uuid.NewString(),
				Value: toJson(t, map[string]string{
					"k1": uuid.NewString(),
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, set)
	}

	res, err := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, res.LogCount)
	require.NotEqualValues(t, 0, res.BlockCount)
	require.False(t, res.Skipped)

	rm := requireSync(t, firstDb)
	require.Len(t, rm.Blocks, 3)
	require.True(t, rm.Settings.Compression)
	require.True(t, rm.Settings.BlockIndex)

	oldSecondBlock, ok := lo.Find(rm.Blocks, func(item storage.BlockFile) bool {
		return item.Keyspace == "second"
	})
	require.True(t, ok)

	set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "first",
			Key:       uuid.NewString(),
			IsDeleted: true,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)

	res, err = firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, res.LogCount)
	require.NotEqualValues(t, 0, res.BlockCount)
	require.False(t, res.Skipped)

	rm = requireSync(t, firstDb)
	require.Len(t, rm.Blocks, 3)
	require.True(t, rm.Settings.Compression)
	require.True(t, rm.Settings.BlockIndex)

	newSecondBlock, ok := lo.Find(rm.Blocks, func(item storage.BlockFile) bool {
		return item.Keyspace == "second"
	})
	require.True(t, ok)

	require.Equal(t, oldSecondBlock, newSecondBlock)
}

func TestCompactBlock_ShouldChangeBlock(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      "first",
			Value: toJson(t, map[string]string{
				"k1": uuid.NewString(),
			}),
		},
		{
			Keyspace: "default",
			Key:      "second",
			Value: toJson(t, map[string]string{
				"k1": uuid.NewString(),
			}),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)

	res, err := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, res.LogCount)
	require.NotEqualValues(t, 0, res.BlockCount)
	require.False(t, res.Skipped)

	rm := requireSync(t, firstDb)
	require.Len(t, rm.Blocks, 1)
	require.True(t, rm.Settings.Compression)
	require.True(t, rm.Settings.BlockIndex)

	set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      "first",
			Value: toJson(t, map[string]string{
				"k1": uuid.NewString(),
			}),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)

	res, err = firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, res.LogCount)
	require.NotEqualValues(t, 0, res.BlockCount)
	require.False(t, res.Skipped)

	newRm := requireSync(t, firstDb)
	require.Len(t, rm.Blocks, 1)
	require.NotEqual(t, newRm.Blocks[0], rm.Blocks[0])
	require.True(t, rm.Settings.Compression)
	require.True(t, rm.Settings.BlockIndex)
}

func TestCompactBlock_OnlyChangedBlocks(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	bigValue := make(map[string]string, 525)
	for i := range 525 {
		bigValue[fmt.Sprintf("%040d", i)] = fmt.Sprintf("%040d", i)
	}
	compactionConfig := maintenance.CompactionConfig{
		MinSize: defaultCompactionConfig.MinSize,
		// 118_000 for the documents, and the 3 pages that the empty table of the vectors takes with its indexes
		BlockSize: 118_000 + 3*4096,
	}

	for i := range 100 {
		set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "third",
				Key:      fmt.Sprintf("%05d", i),
				Value:    toJson(t, bigValue),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, set)
	}

	res, err := firstDb.maintenanceClient.Compact(t.Context(), compactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, res.LogCount)
	require.NotEqualValues(t, 0, res.BlockCount)
	require.False(t, res.Skipped)

	rm := requireSync(t, firstDb)
	require.Len(t, rm.Blocks, 5)
	require.True(t, rm.Settings.Compression)
	require.True(t, rm.Settings.BlockIndex)

	for i := range 100 {
		set, setErr := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "third",
				Key:      fmt.Sprintf("%05d", i+100),
				Value:    toJson(t, bigValue),
			},
		})
		require.NoError(t, setErr)
		require.NotNil(t, set)
	}

	res, err = firstDb.maintenanceClient.Compact(t.Context(), compactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, res.LogCount)
	require.NotEqualValues(t, 0, res.BlockCount)
	require.False(t, res.Skipped)

	rm = requireSync(t, firstDb)
	require.Len(t, rm.Blocks, 9)
	require.True(t, rm.Settings.Compression)
	require.True(t, rm.Settings.BlockIndex)

	for i := range 100 {
		set, setErr := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "third",
				Key:      fmt.Sprintf("%05d", i+200),
				Value:    toJson(t, bigValue),
			},
		})
		require.NoError(t, setErr)
		require.NotNil(t, set)
	}

	res, err = firstDb.maintenanceClient.Compact(t.Context(), compactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, res.LogCount)
	require.NotEqualValues(t, 0, res.BlockCount)
	require.False(t, res.Skipped)

	rm = requireSync(t, firstDb)
	require.Len(t, rm.Blocks, 13)
	require.True(t, rm.Settings.Compression)
	require.True(t, rm.Settings.BlockIndex)

	for i := range 100 {
		set, setErr := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "third",
				Key:      fmt.Sprintf("%05d", i+300),
				Value:    toJson(t, bigValue),
			},
		})
		require.NoError(t, setErr)
		require.NotNil(t, set)
	}

	res, err = firstDb.maintenanceClient.Compact(t.Context(), compactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, res.LogCount)
	require.NotEqualValues(t, 0, res.BlockCount)
	require.False(t, res.Skipped)

	rm = requireSync(t, firstDb)
	require.Len(t, rm.Blocks, 17)
	require.True(t, rm.Settings.Compression)
	require.True(t, rm.Settings.BlockIndex)
}

func TestCompact_MultipleBlockThenRemoveAll(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	key := uuid.NewString()
	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      key,
			Value: toJson(t, map[string]any{
				"k1": uuid.NewString(),
			}),
		},
		{
			Keyspace: "exotic",
			Key:      key,
			Value: toJson(t, map[string]any{
				"k1": uuid.NewString(),
			}),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)
	require.EqualValues(t, 2, set.Version)

	ks, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Len(t, ks, 2)
	require.Equal(t, "default", ks[0].Name)
	require.Equal(t, "exotic", ks[1].Name)

	requireCompact(t, firstDb, defaultCompactionConfig)

	ks, err = firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Len(t, ks, 2)
	require.Equal(t, "default", ks[0].Name)
	require.Equal(t, "exotic", ks[1].Name)

	set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "default",
			Key:       key,
			IsDeleted: true,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)
	require.EqualValues(t, 4, set.Version)

	ks, err = firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Len(t, ks, 1)
	require.Equal(t, "exotic", ks[0].Name)

	requireCompact(t, firstDb, defaultCompactionConfig)

	ks, err = firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Len(t, ks, 1)
	require.Equal(t, "exotic", ks[0].Name)

	md := requireSync(t, firstDb)
	require.Len(t, md.Blocks, 1)
	require.Equal(t, "exotic", md.Blocks[0].Keyspace)
	require.True(t, md.Settings.Compression)
	require.True(t, md.Settings.BlockIndex)
}

func TestCompact_SingleBlockThenRemoveAll(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	key := uuid.NewString()
	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      key,
			Value: toJson(t, map[string]any{
				"k1": uuid.NewString(),
				"k2": uuid.NewString(),
			}),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)
	require.EqualValues(t, 2, set.Version)

	ks, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Len(t, ks, 1)
	require.Equal(t, "default", ks[0].Name)

	requireCompact(t, firstDb, defaultCompactionConfig)

	set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "default",
			Key:       key,
			IsDeleted: true,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)
	require.EqualValues(t, 4, set.Version)

	ks, err = firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Empty(t, ks)

	requireCompact(t, firstDb, defaultCompactionConfig)

	ks, err = firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Empty(t, ks)

	md := requireSync(t, firstDb)
	require.Empty(t, md.Blocks)
	require.True(t, md.Settings.Compression)
	require.True(t, md.Settings.BlockIndex)
}

func TestCompact_BlocksCleaned(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := make([]string, 0, 100)
	for range 100 {
		key := uuid.NewString()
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

	requireCompact(t, firstDb, defaultCompactionConfig)

	metadata := requireSync(t, firstDb)
	require.NotNil(t, metadata)
	require.True(t, metadata.Settings.Compression)
	require.True(t, metadata.Settings.BlockIndex)

	get, err := firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Keyspace: "default",
			Key:      item,
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, 100)

	// keeps the blocks in use while the compaction replaces them
	var stop atomic.Bool
	var readers sync.WaitGroup
	readers.Go(func() {
		for !stop.Load() {
			for kv, err := range firstDb.ListKVs(t.Context(), "default") {
				require.NoError(t, err)
				require.NotNil(t, kv)
			}
		}
	})

	for range 100 {
		version, setErr := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      uuid.NewString(),
				Value: toJson(t, map[string]any{
					"k1": uuid.NewString(),
				}),
			},
		})
		require.NoError(t, setErr)
		require.NotNil(t, version)
	}

	requireCompact(t, firstDb, defaultCompactionConfig)

	newMetadata := requireSync(t, firstDb)
	require.NotEqual(t, metadata.Blocks[0].Name, newMetadata.Blocks[0].Name)
	require.True(t, newMetadata.Settings.Compression)
	require.True(t, newMetadata.Settings.BlockIndex)

	err = firstDb.blockClient.Sync(t.Context(), newMetadata)
	require.NoError(t, err)

	// the old block is removed once its last reader is done
	stop.Store(true)
	readers.Wait()

	vfsClient, err := vfs.New(firstDb.Dir)
	require.NoError(t, err)

	files, err := vfsClient.ListFiles(block.Dir)
	require.NoError(t, err)
	require.Len(t, files, 2)

	for _, file := range files {
		require.Contains(t, file.Name(), newMetadata.Blocks[0].Name)
	}
}

func TestCompact_NewlyCreatedRemovedNoBlock(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := make([]string, 0, 100)
	for range 100 {
		key := uuid.NewString()
		keys = append(keys, key)

		set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      key,
				Value: toJson(t, map[string]any{
					"k1": uuid.NewString(),
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, set)
	}

	for _, key := range keys {
		set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace:  "default",
				Key:       key,
				IsDeleted: true,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, set)
	}

	requireCompact(t, firstDb, defaultCompactionConfig)
}

func TestCompact_ReadYourWrites(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDB := dbs[0]

	const keyspace = "default"

	type Counted struct {
		Count int64 `json:"count"`
	}

	go func() {
		ctx := t.Context()

		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
				res, err := firstDB.maintenanceClient.Compact(ctx, defaultCompactionConfig)
				if ctx.Err() != nil {
					return // canceled mid-call, not a real failure
				}
				if !assert.NoError(t, err) || !assert.NotNil(t, res) {
					return
				}
			}
		}
	}()

	totalWritten := 0

	for range 300 {
		var latest int64

		totalRead := 0

		kvs := firstDB.ListKVs(t.Context(), keyspace)
		for kv, err := range kvs {
			totalRead++
			require.NoError(t, err)

			var c Counted
			err = sonic.Unmarshal(kv.Value, &c)
			require.NoError(t, err)

			key := changelog.DecodePosition(kv.Key)
			require.Equal(t, latest+1, int64(key))
			require.EqualValues(t, key, c.Count)

			latest = int64(key)
		}

		require.Equal(t, totalWritten, totalRead)

		for i := range 10 {
			totalWritten++
			cnt := uint64(int(latest) + i + 1)

			set, err := firstDB.SetKVs(t.Context(), []types.KVSet{
				{
					Keyspace: keyspace,
					Key:      changelog.EncodePosition(cnt),
					Value: toJson(t, map[string]any{
						"count": cnt,
					}),
				},
			})
			require.NoError(t, err)
			require.NotNil(t, set)
		}
	}
}

func TestCompact_KeyspaceWithSpecialCharacters(t *testing.T) {
	t.Parallel()

	for name, keyspaces := range map[string][]string{
		"quote":            {"it's"},
		"question mark":    {"a?b"},
		"hash":             {"a#b"},
		"percent":          {"a%20b"},
		"slash":            {"a/b"},
		"parent directory": {"../escaped"},
		"same clean path":  {"a/b", "a//b"},
		"long":             {strings.Repeat("a", 1_024)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dbs := NewDatabases(t, 1, WithDisableVerbose())
			firstDb := dbs[0]

			gets := make([]types.KVGet, 0, len(keyspaces)*2)
			for _, keyspace := range keyspaces {
				for _, key := range []string{"first", "second"} {
					gets = append(gets, types.KVGet{Keyspace: keyspace, Key: key})

					_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
						{Keyspace: keyspace, Key: key, Value: toJson(t, map[string]any{"k1": uuid.NewString(), "k2": uuid.NewString()})},
					})
					require.NoError(t, err)
				}
			}

			requireCompact(t, firstDb, defaultCompactionConfig)

			// a fresh instance reads from the blocks
			firstDb.OpenNew()

			kvs, err := firstDb.GetKVs(t.Context(), gets)
			require.NoError(t, err)
			require.Len(t, kvs, len(gets))

			require.NoDirExists(t, filepath.Join(firstDb.Dir, "escaped"), "block is stored outside of the blocks directory")
		})
	}
}

// a value which is compressed with S2 because of its size can become tiny once its write timestamp is resolved.
// S2 starts with the length of the value and 123 is '{', the start of an uncompressed value
func TestCompact_WriteTimestampShrinksS2Value(t *testing.T) {
	t.Parallel()

	const (
		resolvedSize = '{'
		timestamp    = "2006-01-02T15:04:05Z"
	)

	build := func(id string, writtenAt string) string {
		return `{"id":"` + id + `","written_at":` + writtenAt + `}`
	}
	id := strings.Repeat("a", resolvedSize-len(build("", `"`+timestamp+`"`)))
	marker := `{"morodb_internal":true,` + strings.Repeat(" ", 8<<20) + `"type":"write_timestamp"}`

	db := NewDatabases(t, 1)[0]
	key := types.KVGet{Keyspace: "default", Key: "key"}

	requireSet(t, db, []types.KVSet{{Keyspace: key.Keyspace, Key: key.Key, Value: []byte(build(id, marker))}})
	// the last changelog is also kept after the compaction and the key must be only in the blocks
	requireSet(t, db, []types.KVSet{{Keyspace: "other", Key: "key", Value: []byte(`{}`)}})

	before, err := db.GetKVs(t.Context(), []types.KVGet{key})
	require.NoError(t, err)
	require.Len(t, before, 1)
	require.Len(t, before[0].Value, resolvedSize)

	requireCompact(t, db, defaultCompactionConfig)
	db.OpenNew()

	after, err := db.GetKVs(t.Context(), []types.KVGet{key})
	require.NoError(t, err)
	require.Len(t, after, 1)
	require.Equal(t, string(before[0].Value), string(after[0].Value))
}

func TestCompact_ChangeCompressionKeepsValues(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]

	want := map[string][]byte{}
	sets := make([]types.KVSet, 0)
	gets := make([]types.KVGet, 0)
	for _, size := range []int{12, 123, 1_023, 1_024, 100_000, 8 << 20, 8<<20 + 1, 12 << 20} {
		key := strconv.Itoa(size)
		value := []byte(`{"k":"` + strings.Repeat("a", size-len(`{"k":""}`)) + `"}`)
		want[key] = value
		sets = append(sets, types.KVSet{Keyspace: "default", Key: key, Value: value})
		gets = append(gets, types.KVGet{Keyspace: "default", Key: key})
	}
	requireSet(t, db, sets)
	requireCompact(t, db, defaultCompactionConfig)

	for _, compression := range []bool{false, true, false} {
		_, err := db.SetSettings(t.Context(), WithSettingCompression(compression))
		require.NoError(t, err)
		requireCompact(t, db, defaultCompactionConfig)
		db.OpenNew()

		got, err := db.GetKVs(t.Context(), gets)
		require.NoError(t, err)
		require.Len(t, got, len(want))
		for _, kv := range got {
			require.True(t, bytes.Equal(want[kv.Key], kv.Value), "compression %t, size %s", compression, kv.Key)
		}
	}
}

func TestCompact_WriteTimestampIsNotChanged(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	key := types.KVGet{Keyspace: "default", Key: "key"}

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{{
		Keyspace: key.Keyspace,
		Key:      key.Key,
		Value:    toJson(t, map[string]any{"written_at": writemarker.Timestamp()}),
	}})
	require.NoError(t, err)

	// separate sets, as the last changelog is also kept after the compaction
	// and the key must be only in the blocks
	for range 2 {
		_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "other", Key: uuid.NewString(), Value: toJson(t, map[string]any{"k": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	before, err := firstDb.GetKVs(t.Context(), []types.KVGet{key})
	require.NoError(t, err)
	require.Len(t, before, 1)

	requireCompact(t, firstDb, defaultCompactionConfig)

	// a fresh instance does not have the compacted changelogs
	firstDb.OpenNew()

	after, err := firstDb.GetKVs(t.Context(), []types.KVGet{key})
	require.NoError(t, err)
	require.Len(t, after, 1)

	// the key was not written in the meantime
	require.Equal(t, before[0].Version, after[0].Version)
	require.Equal(t, string(before[0].Value), string(after[0].Value))
}

func TestCompact_EmptiedBlockNextToRemainingBlocks(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	values := make([]types.KVSet, 0, 100)
	for i := range 100 {
		values = append(values, types.KVSet{
			Keyspace: "default",
			Key:      fmt.Sprintf("%03d", i),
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
	require.Greater(t, res.BlockCount, uint64(2))

	md := requireSync(t, firstDb)
	firstBlock, ok := lo.Find(md.Blocks, func(item storage.BlockFile) bool {
		return item.Keyspace == "default" && item.Low == "000"
	})
	require.True(t, ok)

	// every key of the first block, the other blocks of the keyspace stay
	deletes := make([]types.KVSet, 0)
	for i := range 100 {
		key := fmt.Sprintf("%03d", i)
		if key > firstBlock.High {
			break
		}
		deletes = append(deletes, types.KVSet{Keyspace: "default", Key: key, IsDeleted: true})
	}
	_, err = firstDb.SetKVs(t.Context(), deletes)
	require.NoError(t, err)

	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "other", Key: "key", Value: toJson(t, map[string]any{"id": uuid.NewString()})},
	})
	require.NoError(t, err)

	res, err = firstDb.maintenanceClient.Compact(t.Context(), maintenance.CompactionConfig{MinSize: 100, BlockSize: 1_000})
	require.NoError(t, err)
	require.False(t, res.Skipped)

	count := 0
	for kv, err := range firstDb.ListKVs(t.Context(), "default") {
		require.NoError(t, err)
		require.Greater(t, kv.Key, firstBlock.High)
		count++
	}
	require.Equal(t, 100-len(deletes), count)
}

func TestCompact_FreezeAtLastCompactedVersionKeepsChangesWrittenSince(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := make([]string, 0, 30)
	write := func() {
		for range 10 {
			key := uuid.NewString()
			keys = append(keys, key)

			_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
				{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"k": uuid.NewString()})},
			})
			require.NoError(t, err)
		}
	}

	write()

	sr := newFrozenSnapshot(t, firstDb)

	requireCompact(t, firstDb, defaultCompactionConfig)

	before := requireSync(t, firstDb)

	// written after the frozen version, so the freeze keeps them from being compacted
	write()

	_, err := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)

	after := requireSync(t, firstDb)
	require.GreaterOrEqual(t, after.LowVersion, before.LowVersion, "the compaction moved the low version back")

	require.NoError(t, firstDb.RemoveSnapshotFreeze(t.Context(), sr))

	requireNoSnapshotFreezes(t, firstDb)

	write()

	requireCompact(t, firstDb, defaultCompactionConfig)

	// a new instance only has the logs after the low version and the blocks
	firstDb.OpenNew()

	kvGets := lo.Map(keys, func(key string, _ int) types.KVGet {
		return types.KVGet{Keyspace: "default", Key: key}
	})
	kvs, err := firstDb.GetKVs(t.Context(), kvGets)
	require.NoError(t, err)
	require.Len(t, kvs, len(keys), "changes written while the freeze held the compaction were lost")
}

func TestCompact_FinishWhileWatcherUpdatesLockerDoesNotPanic(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	for i := range 300 {
		_, _, finish, err := firstDb.lockerClient.StartMaintenance(t.Context(), locker.CompactionMaintenance)
		require.NoError(t, err)

		// what the change watcher does after its first change, only a new watcher is written right away
		firstDb.lockerClient.SetWatcher(uint64(i + 1))
		finish()
		firstDb.lockerClient.RemoveWatcher()
	}
}

func TestCompact_SettingsChangeWithNothingToCompact(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := make([]string, 0, 30)
	write := func() {
		for range 10 {
			key := uuid.NewString()
			keys = append(keys, key)

			_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
				{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"k": uuid.NewString()})},
			})
			require.NoError(t, err)
		}
	}

	write()

	sr := newFrozenSnapshot(t, firstDb)

	requireCompact(t, firstDb, defaultCompactionConfig)

	before := requireSync(t, firstDb)

	// written after the frozen version, so the freeze keeps them from being compacted
	write()

	_, err := firstDb.SetSettings(t.Context(), WithSettingCompression(false))
	require.NoError(t, err)

	res, err := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.False(t, res.Skipped, "the settings change was not applied")

	settings, err := firstDb.GetSettings(t.Context())
	require.NoError(t, err)
	require.False(t, settings.Compression)
	require.Nil(t, settings.NextCompression)

	after := requireSync(t, firstDb)
	require.GreaterOrEqual(t, after.LowVersion, before.LowVersion, "the compaction moved the low version back")

	require.NoError(t, firstDb.RemoveSnapshotFreeze(t.Context(), sr))

	requireNoSnapshotFreezes(t, firstDb)

	write()

	requireCompact(t, firstDb, defaultCompactionConfig)

	// a new instance only has the logs after the low version and the blocks
	firstDb.OpenNew()

	kvGets := lo.Map(keys, func(key string, _ int) types.KVGet {
		return types.KVGet{Keyspace: "default", Key: key}
	})
	kvs, err := firstDb.GetKVs(t.Context(), kvGets)
	require.NoError(t, err)
	require.Len(t, kvs, len(keys), "changes written while the freeze held the compaction were lost")
}

func requireCompact(t testing.TB, db *DatabaseTestImpl, cfg maintenance.CompactionConfig) *maintenance.CompactionResult {
	t.Helper()

	res, err := db.maintenanceClient.Compact(t.Context(), cfg)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.False(t, res.Skipped)
	return res
}

func requireSync(t testing.TB, db *DatabaseTestImpl) changelog.StorageMetadata {
	t.Helper()

	sm, err := db.changelogClient.Sync()
	require.NoError(t, err)
	return sm
}

// Windows reserves these names for devices, so their local directories are named differently there
func TestCompact_ReservedWindowsNamesAsKeyspaces(t *testing.T) {
	t.Parallel()

	keyspaces := []string{"con", "nul", "aux", "com1"}
	objectStorage := NewMemoryObjectStorage(false)
	dataDir := t.TempDir()

	open := func() *DatabaseImpl {
		db, err := Open(t.Context(), ObjectStorageConfig{},
			WithDataDirectory(dataDir), withCustomObjectStorageClient(objectStorage))
		require.NoError(t, err)
		return db.(*DatabaseImpl)
	}
	set := func(db *DatabaseImpl, keyspace string) {
		_, err := db.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: keyspace, Key: "key", Value: toJson(t, map[string]any{"id": uuid.NewString()})},
		})
		require.NoError(t, err)
	}
	requireReadable := func(db *DatabaseImpl) {
		for _, keyspace := range keyspaces {
			kvs, err := db.GetKVs(t.Context(), []types.KVGet{{Keyspace: keyspace, Key: "key"}})
			require.NoError(t, err)
			require.Len(t, kvs, 1)
		}
	}

	db := open()
	// twice, so that the second compaction rewrites the existing blocks
	for range 2 {
		for _, keyspace := range keyspaces {
			set(db, keyspace)
		}
		// the last changelog is kept after a compaction, so it must not be the one with the keys
		set(db, "other")

		_, err := db.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
		require.NoError(t, err)
		requireReadable(db)
	}
	require.NoError(t, db.Close(t.Context()))

	// the names in the object storage are the original ones
	stored := make(map[string]struct{})
	for object, err := range objectStorage.ListObjects(t.Context(), objectstorage.ListObjectsOptions{Prefix: new(block.Dir + "/")}) {
		require.NoError(t, err)
		stored[strings.Split(object.Key, "/")[1]] = struct{}{}
	}
	for _, keyspace := range keyspaces {
		require.Contains(t, stored, keyspace)
	}

	// the local blocks are kept and used after a restart
	db = open()
	requireReadable(db)
	require.NoError(t, db.Close(t.Context()))
}

// the compacted changes are removed from the replay log while the database is opened, even when there is nothing to sync.
// A later sync can run next to a read that still needs them
func TestCompact_ReplayLogIsCleanedOnOpen(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	for i := range 20 {
		setExpiringKeys(t, db, 0, strconv.Itoa(i))
	}
	requireCompact(t, db, defaultCompactionConfig)

	// syncs the compaction, so the next open has no changes
	sm := requireSync(t, db)
	require.NotZero(t, sm.LowVersion)
	db.Reopen()

	replayLog, err := sql.Open(extendedsqlite.ReplayLogDriver,
		extendedsqlite.ConnectionParameters(filepath.Join(db.Dir, "replay.log")).Replay().Build())
	require.NoError(t, err)
	defer func() { require.NoError(t, replayLog.Close()) }()

	_, err = replayLog.ExecContext(t.Context(),
		`INSERT INTO kvs (keyspace, key, value, is_deleted, version) VALUES ('default', 'compacted', '{}', 0, ?)`, sm.LowVersion-1)
	require.NoError(t, err)

	db.Reopen()

	var count int
	require.NoError(t, replayLog.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM kvs WHERE version < ?", sm.LowVersion).Scan(&count))
	require.Zero(t, count)
}

// blockFileSizes returns the sizes of the block files of the keyspace in key order
func blockFileSizes(t *testing.T, db *DatabaseTestImpl, keyspace string) []int64 {
	t.Helper()

	var sizes []int64
	for _, blockFile := range requireSync(t, db).Blocks {
		if blockFile.Keyspace != keyspace {
			continue
		}
		object, err := db.objectStorageClient.GetObject(t.Context(),
			block.BasePath(blockFile.KeyspacePath, blockFile.Name)+block.FileExtension)
		require.NoError(t, err)
		size, err := io.Copy(io.Discard, object.Body)
		require.NoError(t, err)
		require.NoError(t, object.Body.Close())
		sizes = append(sizes, size)
	}
	return sizes
}

// requireBlockSizes checks the sizes of all blocks except the last one, no value is larger than maxValueSize
func requireBlockSizes(t *testing.T, sizes []int64, blockSize int64, maxValueSize int64) {
	t.Helper()

	require.Greater(t, len(sizes), 2)
	for _, size := range sizes[:len(sizes)-1] {
		// the row is in up to two more pages
		require.InDelta(t, blockSize, size, float64(maxValueSize)/2+2*4096, "%v", sizes)
	}
	require.LessOrEqual(t, sizes[len(sizes)-1], blockSize+blockSize/10)
}

func TestCompact_BlockSizes(t *testing.T) {
	t.Parallel()

	const (
		blockSize    = 512 * 1024
		maxValueSize = 20_000
	)
	compactionConfig := maintenance.CompactionConfig{MinSize: 1, BlockSize: blockSize}

	db := NewDatabases(t, 1)[0]
	rnd := rand.New(rand.NewPCG(1, 2))

	want := make(map[string]string)
	write := func(low, high int) {
		sets := make([]types.KVSet, 0, high-low)
		for i := low; i < high; i++ {
			raw := make([]byte, 1+rnd.IntN(maxValueSize/2-100)/(1+rnd.IntN(10)))
			for j := range raw {
				raw[j] = byte(rnd.Uint32())
			}
			set := types.KVSet{Keyspace: "default", Key: fmt.Sprintf("%05d", i), Value: toJson(t, map[string]string{"v": hex.EncodeToString(raw)})}
			if rnd.IntN(3) == 0 {
				set.ExpiresAt = &expiremarker.ExpireMarker{TTL: new(uint64(24 * 60 * 60))}
			}
			want[set.Key] = string(set.Value)
			sets = append(sets, set)
		}
		requireSet(t, db, sets)
	}

	check := func() {
		requireBlockSizes(t, blockFileSizes(t, db, "default"), blockSize, maxValueSize)

		got := make(map[string]string)
		for kv, err := range db.ListKVs(t.Context(), "default") {
			require.NoError(t, err)
			got[kv.Key] = string(kv.Value)
		}
		require.Equal(t, want, got)
	}

	write(1_000, 2_500)
	requireCompact(t, db, compactionConfig)
	check()

	// before, in and after the existing blocks
	for _, low := range []int{0, 1_200, 2_600} {
		write(low, low+300)
		requireCompact(t, db, compactionConfig)
		check()
	}
}

func TestCompact_BlockSizeChangeAppliesToChangedKeyspaces(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]

	const valueSize = 700
	newSet := func(keyspace string, i int) types.KVSet {
		return types.KVSet{
			Keyspace: keyspace,
			Key:      fmt.Sprintf("%05d", i),
			Value:    toJson(t, map[string]string{"id": uuid.NewString() + strings.Repeat("a", valueSize)}),
		}
	}

	var sets []types.KVSet
	for _, keyspace := range []string{"changed", "unchanged"} {
		for i := range 2_000 {
			sets = append(sets, newSet(keyspace, i))
		}
	}
	requireSet(t, db, sets)

	requireCompact(t, db, maintenance.CompactionConfig{MinSize: 1, BlockSize: 1 << 30})
	require.Len(t, blockFileSizes(t, db, "changed"), 1)
	unchanged := blockFileSizes(t, db, "unchanged")
	require.Len(t, unchanged, 1)

	const blockSize = 64 * 1024
	compactionConfig := maintenance.CompactionConfig{MinSize: 1, BlockSize: blockSize}

	// a change of the block size alone does not start a compaction
	res, err := db.maintenanceClient.Compact(t.Context(), compactionConfig)
	require.NoError(t, err)
	require.True(t, res.Skipped)

	requireSet(t, db, []types.KVSet{newSet("changed", 0)})
	requireCompact(t, db, compactionConfig)
	requireBlockSizes(t, blockFileSizes(t, db, "changed"), blockSize, valueSize)
	require.Equal(t, unchanged, blockFileSizes(t, db, "unchanged"))
}
