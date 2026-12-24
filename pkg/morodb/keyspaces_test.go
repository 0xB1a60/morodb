package morodb

import (
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/ioconcurrency"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func TestKeyspaces_Empty(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keyspaces, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Empty(t, keyspaces)
}

func TestKeyspaces_OnlyChangelogNonDeleted(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keyspaces := writeRandomKeyspaces(t, firstDb, 1234)

	sort.Strings(keyspaces)

	listedKeyspaces, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)

	listed := lo.Map(listedKeyspaces, func(item Keyspace, index int) string {
		return item.Name
	})
	sort.Strings(listed)

	require.Equal(t, keyspaces, listed)
}

func TestKeyspaces_BlockAndChangelogNonDeleted(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keyspaces := writeRandomKeyspaces(t, firstDb, 1234)

	sort.Strings(keyspaces)

	listedKeyspaces, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)

	listed := lo.Map(listedKeyspaces, func(item Keyspace, index int) string {
		return item.Name
	})
	sort.Strings(listed)

	require.Equal(t, keyspaces, listed)

	block := requireCompact(t, firstDb, defaultCompactionConfig)
	require.EqualValues(t, 1235, block.LogCount)
	require.EqualValues(t, 1234, block.BlockCount)

	keyspaces = append(keyspaces, writeRandomKeyspaces(t, firstDb, 1234)...)

	sort.Strings(keyspaces)

	listedKeyspaces, err = firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)

	listed = lo.Map(listedKeyspaces, func(item Keyspace, index int) string {
		return item.Name
	})
	sort.Strings(listed)

	require.Equal(t, keyspaces, listed)
}

func TestKeyspaces_HasChangelogOnlyDeleted(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	key := uuid.NewString()

	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "first",
			Key:      key,
			Value: toJson(t, map[string]any{
				"key2": "value2",
			}),
		},
	})
	require.NoError(t, err)
	require.EqualValues(t, 2, set.Version)

	set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "first",
			Key:       key,
			IsDeleted: true,
		},
	})
	require.NoError(t, err)
	require.EqualValues(t, 3, set.Version)

	listedKeyspaces, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Empty(t, listedKeyspaces)
}

func TestKeyspaces_MoreInBlockThanDeleted(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keyspace := uuid.NewString()

	for range 1234 {
		version, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: keyspace,
				Key:      uuid.NewString(),
				Value: toJson(t, map[string]any{
					"key2": "value2",
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, version)
	}

	listedKeyspaces, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Len(t, listedKeyspaces, 1)

	require.Equal(t, keyspace, listedKeyspaces[0].Name)

	block := requireCompact(t, firstDb, defaultCompactionConfig)
	require.EqualValues(t, 1235, block.LogCount)
	require.EqualValues(t, 1, block.BlockCount)

	for range 1233 {
		version, setErr := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace:  keyspace,
				Key:       uuid.NewString(),
				IsDeleted: true,
			},
		})
		require.NoError(t, setErr)
		require.NotNil(t, version)
	}

	listedKeyspaces, err = firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Len(t, listedKeyspaces, 1)

	require.Equal(t, keyspace, listedKeyspaces[0].Name)
}

func TestKeyspaces_Mixed(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	firstKeyspace := uuid.NewString()

	for range 5 {
		version, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: firstKeyspace,
				Key:      uuid.NewString(),
				Value: toJson(t, map[string]any{
					"key2": "value2",
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, version)
	}

	listedKeyspaces, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Len(t, listedKeyspaces, 1)

	require.Equal(t, firstKeyspace, listedKeyspaces[0].Name)

	block := requireCompact(t, firstDb, defaultCompactionConfig)
	require.EqualValues(t, 6, block.LogCount)
	require.EqualValues(t, 1, block.BlockCount)

	secondKeyspace := uuid.NewString()

	version, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: secondKeyspace,
			Key:      uuid.NewString(),
			Value: toJson(t, map[string]any{
				"key2": "value2",
			}),
		},
		{
			Keyspace:  secondKeyspace,
			Key:       uuid.NewString(),
			IsDeleted: true,
		},
		{
			Keyspace:  firstKeyspace,
			Key:       uuid.NewString(),
			IsDeleted: true,
		},
		{
			Keyspace:  firstKeyspace,
			Key:       uuid.NewString(),
			IsDeleted: true,
		},
		{
			Keyspace:  firstKeyspace,
			Key:       uuid.NewString(),
			IsDeleted: true,
		},
		{
			Keyspace:  firstKeyspace,
			Key:       uuid.NewString(),
			IsDeleted: true,
		},
		{
			Keyspace:  firstKeyspace,
			Key:       uuid.NewString(),
			IsDeleted: true,
		},
		{
			Keyspace:  firstKeyspace,
			Key:       uuid.NewString(),
			IsDeleted: true,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, version)

	listedKeyspaces, err = firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Len(t, listedKeyspaces, 2)

	hasFirst := false
	hasSecond := false
	for _, keyspace := range listedKeyspaces {
		if keyspace.Name == firstKeyspace {
			hasFirst = true
			continue
		}
		if keyspace.Name == secondKeyspace {
			hasSecond = true
			continue
		}
	}

	require.True(t, hasFirst)
	require.True(t, hasSecond)
}

func TestWithListKeyspacesReVerifyLatest(t *testing.T) {
	t.Parallel()

	require.False(t, ListKeyspacesConfig{}.ReVerifyLatest)

	var cfg ListKeyspacesConfig
	WithListKeyspacesReVerifyLatest()(&cfg)

	require.True(t, cfg.ReVerifyLatest)
}

func TestListKeyspaces_WithReVerifyLatest(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	writer, reader := dbs[0], dbs[1]

	_, err := writer.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "ks", Key: "k1", Value: toJson(t, map[string]any{"n": 5})},
	})
	require.NoError(t, err)

	got, err := reader.ListKeyspaces(t.Context(), WithListKeyspacesReVerifyLatest())

	require.NoError(t, err)
	require.Equal(t, []Keyspace{{Name: "ks"}}, got)
}

func TestKeyspaces_DeletedSomeOfCompactedKeys(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	for _, key := range []string{"a", "b", "c"} {
		_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "ks", Key: key, Value: toJson(t, map[string]any{"k": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	requireCompact(t, firstDb, defaultCompactionConfig)

	// the last one, as its changelog is also kept after the compaction
	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{{Keyspace: "ks", Key: "c", IsDeleted: true}})
	require.NoError(t, err)

	// a fresh instance does not have the compacted changelogs
	firstDb.OpenNew()

	kvs, err := firstDb.GetKVs(t.Context(), []types.KVGet{{Keyspace: "ks", Key: "b"}})
	require.NoError(t, err)
	require.Len(t, kvs, 1)

	keyspaces, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Equal(t, []Keyspace{{Name: "ks"}}, keyspaces)
}

func TestKeyspaces_OnlyExpired(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "ks",
			Key:       "key",
			Value:     toJson(t, map[string]any{"k": "v"}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(1))},
		},
	})
	require.NoError(t, err)

	time.Sleep(2 * time.Second)

	for _, err := range firstDb.ListKVs(t.Context(), "ks") {
		require.NoError(t, err)
		require.Fail(t, "the key should be expired")
	}

	keyspaces, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Empty(t, keyspaces)
}

func TestKeyspaces_OnlyExpiredInLogWithBlocks(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "live", Key: "a", Value: toJson(t, map[string]any{"k": uuid.NewString()})},
		{Keyspace: "live", Key: "b", Value: toJson(t, map[string]any{"k": uuid.NewString()})},
		{Keyspace: "live", Key: "c", Value: toJson(t, map[string]any{"k": uuid.NewString()})},
	})
	require.NoError(t, err)

	requireCompact(t, firstDb, defaultCompactionConfig)

	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "expired",
			Key:       "key",
			Value:     toJson(t, map[string]any{"k": "v"}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(1))},
		},
	})
	require.NoError(t, err)

	time.Sleep(2 * time.Second)

	kvs, err := firstDb.GetKVs(t.Context(), []types.KVGet{{Keyspace: "expired", Key: "key"}})
	require.NoError(t, err)
	require.Empty(t, kvs)

	keyspaces, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Equal(t, []Keyspace{{Name: "live"}}, keyspaces)
}

func TestKeyspaces_CompactedKeysOverwrittenWithExpired(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := []string{"a", "b", "c"}

	values := make([]types.KVSet, 0, len(keys))
	for _, key := range keys {
		values = append(values, types.KVSet{
			Keyspace: "ks", Key: key, Value: toJson(t, map[string]any{"k": uuid.NewString()}),
		})
	}
	_, err := firstDb.SetKVs(t.Context(), values)
	require.NoError(t, err)

	requireCompact(t, firstDb, defaultCompactionConfig)

	// the compacted keys are still in the block, but are hidden by the expired ones in the log
	for i := range values {
		values[i].ExpiresAt = &expiremarker.ExpireMarker{TTL: new(uint64(2))}
	}
	_, err = firstDb.SetKVs(t.Context(), values)
	require.NoError(t, err)

	keyspaces, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Equal(t, []Keyspace{{Name: "ks"}}, keyspaces)

	time.Sleep(3 * time.Second)

	keyspaces, err = firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Empty(t, keyspaces)
}

func TestKeyspaces_OnlyExpiredInBlocks(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "expired",
			Key:       "key",
			Value:     toJson(t, map[string]any{"k": uuid.NewString()}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(3))},
		},
	})
	require.NoError(t, err)

	// separate sets, as the last changelog is also kept after the compaction
	// and the expiring key must be only in the blocks
	for _, key := range []string{"a", "b"} {
		_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "live", Key: key, Value: toJson(t, map[string]any{"k": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	res := requireCompact(t, firstDb, defaultCompactionConfig)
	require.EqualValues(t, 2, res.BlockCount)

	// a fresh instance does not have the compacted changelogs
	firstDb.OpenNew()

	time.Sleep(4 * time.Second)

	kvs, err := firstDb.GetKVs(t.Context(), []types.KVGet{{Keyspace: "expired", Key: "key"}})
	require.NoError(t, err)
	require.Empty(t, kvs)

	keyspaces, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Equal(t, []Keyspace{{Name: "live"}}, keyspaces)
}

func TestKeyspaces_ExpiredInBlocksWithDeletedInLog(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "gone",
			Key:       "a",
			Value:     toJson(t, map[string]any{"k": uuid.NewString()}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(3))},
		},
		{
			Keyspace:  "gone",
			Key:       "b",
			Value:     toJson(t, map[string]any{"k": uuid.NewString()}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(3))},
		},
		{Keyspace: "gone", Key: "c", Value: toJson(t, map[string]any{"k": uuid.NewString()})},
	})
	require.NoError(t, err)

	// separate sets, as the last changelog is also kept after the compaction
	// and the expiring keys must be only in the blocks
	for _, key := range []string{"a", "b"} {
		_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "live", Key: key, Value: toJson(t, map[string]any{"k": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	res := requireCompact(t, firstDb, defaultCompactionConfig)
	require.EqualValues(t, 2, res.BlockCount)

	// a fresh instance does not have the compacted changelogs
	firstDb.OpenNew()

	// the only key that does not expire
	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{{Keyspace: "gone", Key: "c", IsDeleted: true}})
	require.NoError(t, err)

	time.Sleep(4 * time.Second)

	kvs, err := firstDb.GetKVs(t.Context(), []types.KVGet{
		{Keyspace: "gone", Key: "a"},
		{Keyspace: "gone", Key: "b"},
		{Keyspace: "gone", Key: "c"},
	})
	require.NoError(t, err)
	require.Empty(t, kvs)

	// the block has more keys than the deleted ones in the log, but the rest of them are expired
	keyspaces, err := firstDb.ListKeyspaces(t.Context())
	require.NoError(t, err)
	require.Equal(t, []Keyspace{{Name: "live"}}, keyspaces)
}

// ListKeyspaces checks every keyspace to recheck in a goroutine that holds a token of the process wide
// ioconcurrency limiter, and in it reads the blocks, which loads them when the block version changed.
// The load takes a token of the same limiter for each block, so with at least ioconcurrency.Max keyspaces
// to recheck all the tokens are held by the checks waiting for the load, which waits for a token: it never returns.
func TestKeyspaces_ManyExpiringKeyspacesInNotYetLoadedBlocks(t *testing.T) {
	t.Parallel()

	// closed at the end, as Close waits for the in-flight ListKeyspaces
	dbs := NewDatabases(t, 2, WithSkipClose())
	writer, reader := dbs[0], dbs[1]

	values := make([]types.KVSet, 0, ioconcurrency.Max)
	for i := range ioconcurrency.Max {
		values = append(values, types.KVSet{
			Keyspace:  fmt.Sprintf("expiring-%d", i),
			Key:       "key",
			Value:     toJson(t, map[string]any{"k": uuid.NewString()}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(3600))},
		})
	}
	_, err := writer.SetKVs(t.Context(), values)
	require.NoError(t, err)

	// the last changelog is kept after the compaction, so the expiring keys are only in the blocks
	_, err = writer.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "live", Key: "key", Value: toJson(t, map[string]any{"k": uuid.NewString()})},
	})
	require.NoError(t, err)

	requireCompact(t, writer, defaultCompactionConfig)

	// the reader has not loaded the new blocks yet
	var keyspaces []Keyspace
	done := make(chan struct{})
	go func() {
		defer close(done)
		keyspaces, err = reader.ListKeyspaces(t.Context())
	}()

	select {
	case <-done:
		require.NoError(t, err)
		require.Len(t, keyspaces, ioconcurrency.Max+1)
	case <-time.After(30 * time.Second):
		t.Fatal("ListKeyspaces did not return")
	}

	require.NoError(t, writer.Close(t.Context()))
	require.NoError(t, reader.Close(t.Context()))
}

func TestKeyspaces_MoreKeyspacesThanBlockOpenAllowed(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	writer, reader := dbs[0], dbs[1]

	// well above the default BlockOpenAllowed of 100
	const keyspaceCount = 1_000

	values := make([]types.KVSet, 0, keyspaceCount)
	for i := range keyspaceCount {
		values = append(values, types.KVSet{
			Keyspace:  fmt.Sprintf("expiring-%04d", i),
			Key:       "key",
			Value:     toJson(t, map[string]any{"k": uuid.NewString()}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(3600))},
		})
	}
	_, err := writer.SetKVs(t.Context(), values)
	require.NoError(t, err)

	// the last changelog is kept after the compaction, so the expiring keys are only in the blocks
	_, err = writer.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "live", Key: "key", Value: toJson(t, map[string]any{"k": uuid.NewString()})},
	})
	require.NoError(t, err)

	requireCompact(t, writer, defaultCompactionConfig)

	// the eviction races with the open, repeated to hit it
	for range 50 {
		var keyspaces []Keyspace
		done := make(chan struct{})
		go func() {
			defer close(done)
			keyspaces, err = reader.ListKeyspaces(t.Context())
		}()

		select {
		case <-done:
			require.NoError(t, err)
			require.Len(t, keyspaces, keyspaceCount+1)
		case <-time.After(30 * time.Second):
			t.Fatal("ListKeyspaces did not return")
		}
	}
}

func writeRandomKeyspaces(t testing.TB, db *DatabaseTestImpl, count int) []string {
	t.Helper()

	keyspaces := make([]string, 0, count)
	for range count {
		keyspace := uuid.NewString()
		keyspaces = append(keyspaces, keyspace)

		version, err := db.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: keyspace,
				Key:      uuid.NewString(),
				Value: toJson(t, map[string]any{
					"key2": "value2",
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, version)
	}
	return keyspaces
}
