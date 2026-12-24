package morodb

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
	"github.com/0xB1a60/morodb/pkg/morodb/writetimestamp"
)

func TestGetExists_NotFound(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	for i := range 11 {

		keys := make([]string, 0, i)
		for range i + 1 {
			keys = append(keys, uuid.NewString())
		}

		exist, err := firstDb.ExistKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
			return types.KVGet{
				Key:      item,
				Keyspace: "default",
			}
		}))
		require.NoError(t, err)
		require.Empty(t, exist)

		get, err := firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
			return types.KVGet{
				Key:      item,
				Keyspace: "default",
			}
		}))
		require.NoError(t, err)
		require.Empty(t, get)
	}
}

func TestBasicFlow(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	require.EqualValues(t, 1, firstDb.changelogClient.GetLatestKnownVersion())

	get, err := firstDb.GetKVs(t.Context(), lo.Map([]string{"key1", "key2", "key3"}, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Empty(t, get)

	exist, err := firstDb.ExistKVs(t.Context(), lo.Map([]string{"key1", "key2", "key3"}, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Empty(t, exist)

	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      "key1",
			Value: toJson(t, map[string]any{
				"embeded1": 1,
			}),
		},
		{
			Keyspace: "default",
			Key:      "key2",
			Value: toJson(t, map[string]any{
				"embeded2": 2,
			}),
		},
		{
			Keyspace: "default",
			Key:      "key3",
			Value: toJson(t, map[string]any{
				"embeded3":        3,
				"write_timestamp": writetimestamp.Build(),
			}),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)

	getKVs, err := firstDb.GetKVs(t.Context(), lo.Map([]string{"key1", "key2", "key3", "key4"}, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, getKVs, 3)

	for _, kv := range getKVs {
		require.Equal(t, "default", kv.Keyspace)

		asJson := fromJson[map[string]any](t, kv.Value)
		require.Equal(t, kv.Version, set.Version)

		if kv.Key == "key1" {
			require.EqualValues(t, 1, asJson["embeded1"])
			require.Len(t, asJson, 1)
			continue
		}

		if kv.Key == "key2" {
			require.EqualValues(t, 2, asJson["embeded2"])
			require.Len(t, asJson, 1)
			continue
		}

		if kv.Key == "key3" {
			require.EqualValues(t, 3, asJson["embeded3"])
			require.True(t, isValidRFC3339(asJson["write_timestamp"].(string)))
			require.Len(t, asJson, 2)
			continue
		}
		require.Fail(t, "unexpected key", kv.Keyspace, kv.Key)
	}

	set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      "key1",
			Value: toJson(t, map[string]any{
				"embeded1":        1,
				"another-field":   uuid.NewString(),
				"write_timestamp": writetimestamp.Build(),
			}),
		},
		{
			Keyspace:  "default",
			Key:       "key3",
			IsDeleted: true,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)

	exist, err = firstDb.ExistKVs(t.Context(), lo.Map([]string{"key1", "key2", "key3"}, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, exist, 2)

	for _, k := range exist {
		require.Equal(t, "default", k.Keyspace)

		if k.Key == "key1" {
			require.Equal(t, set.Version, k.Version)
			continue
		}
		if k.Key == "key2" {
			require.Equal(t, set.Version-1, k.Version)
			continue
		}
		require.Fail(t, "unexpected key")
	}

	get, err = firstDb.GetKVs(t.Context(), lo.Map([]string{"key1", "key2", "key3", "key4"}, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, 2)

	for _, kv := range get {
		require.Equal(t, "default", kv.Keyspace)

		asJson := fromJson[map[string]any](t, kv.Value)

		if kv.Key == "key1" {
			require.Equal(t, set.Version, kv.Version)
			require.EqualValues(t, 1, asJson["embeded1"])
			require.NotEmpty(t, asJson["another-field"])
			require.True(t, isValidRFC3339(asJson["write_timestamp"].(string)))
			require.Len(t, asJson, 3)
			continue
		}
		if kv.Key == "key2" {
			require.Equal(t, set.Version-1, kv.Version)
			require.EqualValues(t, 2, asJson["embeded2"])
			require.Len(t, asJson, 1)
			continue
		}
		require.Fail(t, "unexpected key")
	}

	listCount := 0
	for kv, err := range firstDb.ListKVs(context.Background(), "default") {
		listCount++
		require.NoError(t, err)

		val, err := kv.ValueFunc(t.Context())
		require.NoError(t, err)

		asJson := fromJson[map[string]any](t, val)

		if kv.Key == "key1" {
			require.Equal(t, set.Version, kv.Version)
			require.EqualValues(t, 1, asJson["embeded1"])
			require.NotEmpty(t, asJson["another-field"])
			require.True(t, isValidRFC3339(asJson["write_timestamp"].(string)))
			require.Len(t, asJson, 3)
			continue
		}
		if kv.Key == "key2" {
			require.Equal(t, set.Version-1, kv.Version)
			require.EqualValues(t, 2, asJson["embeded2"])
			require.Len(t, asJson, 1)
			continue
		}
		require.Fail(t, "unexpected key")
	}
	require.Equal(t, 2, listCount)
}

func TestGetCompactThenDelete(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	go func() {
		for {
			v, err := firstDb.SetKVs(t.Context(), []types.KVSet{
				{
					Keyspace: "any",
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
			time.Sleep(5 * time.Millisecond)
		}
	}()

	go func() {
		for {
			v, err := firstDb.GetKVs(t.Context(), []types.KVGet{
				{
					Keyspace: "any",
					Key:      uuid.NewString(),
				},
			})
			if err != nil && (errors.Is(err, ErrClosed) || errors.Is(err, context.Canceled)) {
				return
			}
			if !assert.NoError(t, err) || !assert.NotNil(t, v) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	keyspace := "default"

	keys := make([]string, 0)
	for range 100 {
		key := uuid.NewString()
		keys = append(keys, key)

		version, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: keyspace,
				Key:      key,
				Value: toJson(t, map[string]any{
					"k": "v",
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, version)
	}

	res, err := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, res.LogCount)
	require.NotEqualValues(t, 0, res.BlockCount)
	require.False(t, res.Skipped)

	get, err := firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: keyspace,
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))

	set, err := firstDb.SetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVSet {
		return types.KVSet{
			Keyspace:  keyspace,
			Key:       item,
			IsDeleted: true,
		}
	}))
	require.NoError(t, err)
	require.NotNil(t, *set)

	for _, key := range keys {
		v, setErr := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Key:       key,
				Keyspace:  keyspace,
				IsDeleted: true,
			},
		})
		require.NoError(t, setErr)
		require.NotNil(t, v)
	}

	keys = make([]string, 0)
	for range 25 {
		key := uuid.NewString()
		keys = append(keys, key)

		version, setErr := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: keyspace,
				Key:      key,
				Value: toJson(t, map[string]any{
					"k": "v",
				}),
			},
		})
		require.NoError(t, setErr)
		require.NotNil(t, version)
	}

	get, err = firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: keyspace,
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))
}

func TestWithGetReVerifyLatest(t *testing.T) {
	t.Parallel()

	require.False(t, GetConfig{}.ReVerifyLatest)

	var cfg GetConfig
	WithGetReVerifyLatest()(&cfg)

	require.True(t, cfg.ReVerifyLatest)
}

func TestGetKVs_WithReVerifyLatest(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	writer, reader := dbs[0], dbs[1]

	_, err := writer.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "ks", Key: "k1", Value: toJson(t, map[string]any{"n": 5})},
		{Keyspace: "ks", Key: "k2", Value: toJson(t, map[string]any{"n": 50})},
	})
	require.NoError(t, err)

	got, err := reader.GetKVs(t.Context(),
		[]types.KVGet{{Keyspace: "ks", Key: "k1"}, {Keyspace: "ks", Key: "k2"}}, WithGetReVerifyLatest())

	require.NoError(t, err)
	require.Len(t, got, 2)
}

func TestGet_WriteTimestamp_SpecialFieldNames(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	for i, field := range []string{"plain", "with.dot", "user@example.com", "a|b", `a\|b`, "#1", "@pretty", "!a", ":a", ":1", "{a", "[a"} {
		t.Run(field, func(t *testing.T) {
			key := types.KVGet{Keyspace: "default", Key: fmt.Sprintf("key%d", i)}

			_, err := firstDb.SetKVs(t.Context(), []types.KVSet{{
				Keyspace: key.Keyspace,
				Key:      key.Key,
				Value:    toJson(t, map[string]any{field: writetimestamp.Build(), "nested|field": map[string]any{field: writetimestamp.Build()}}),
			}})
			require.NoError(t, err)

			kvs, err := firstDb.GetKVs(t.Context(), []types.KVGet{key})
			require.NoError(t, err)
			require.Len(t, kvs, 1)

			// the placeholder must be replaced with the time of the write
			actual := fromJson[map[string]any](t, kvs[0].Value)
			value, ok := actual[field].(string)
			require.True(t, ok, string(kvs[0].Value))
			require.True(t, isValidRFC3339(value))

			// and nothing else must be changed
			require.Equal(t, map[string]any{
				field:          value,
				"nested|field": map[string]any{field: value},
			}, actual)
		})
	}
}

func TestGet_WriteTimestamp_InsideEmptyFieldName(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	key := types.KVGet{Keyspace: "default", Key: "key"}

	// an empty field name is valid in JSON
	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{{
		Keyspace: key.Keyspace,
		Key:      key.Key,
		Value:    toJson(t, map[string]any{"": map[string]any{"x": writetimestamp.Build()}, "x": "original"}),
	}})
	require.NoError(t, err)

	kvs, err := firstDb.GetKVs(t.Context(), []types.KVGet{key})
	require.NoError(t, err)
	require.Len(t, kvs, 1)

	actual := fromJson[map[string]any](t, kvs[0].Value)

	// the field with the same name in the root is not a placeholder
	require.Equal(t, "original", actual["x"], string(kvs[0].Value))

	nested, ok := actual[""].(map[string]any)
	require.True(t, ok, string(kvs[0].Value))
	value, ok := nested["x"].(string)
	require.True(t, ok, string(kvs[0].Value))
	require.True(t, isValidRFC3339(value))
}

// the bug is visible only when the local timezone is not UTC
func TestGet_WriteTimestamp_SameAfterReopen(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	key := types.KVGet{Keyspace: "default", Key: "key"}

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{{
		Keyspace: key.Keyspace,
		Key:      key.Key,
		Value:    toJson(t, map[string]any{"written_at": writetimestamp.Build()}),
	}})
	require.NoError(t, err)

	before, err := firstDb.GetKVs(t.Context(), []types.KVGet{key})
	require.NoError(t, err)
	require.Len(t, before, 1)

	// after it the write timestamp is loaded from the local storage
	firstDb.Reopen()

	after, err := firstDb.GetKVs(t.Context(), []types.KVGet{key})
	require.NoError(t, err)
	require.Len(t, after, 1)

	// nothing was written in the meantime
	require.Equal(t, before[0].Version, after[0].Version)
	require.Equal(t, string(before[0].Value), string(after[0].Value))
}

func TestGet_TTLOfOwnLogAfterGarbageCollection(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	writer, compactor := dbs[0], dbs[1]

	for range 5 {
		_, err := writer.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "other", Key: uuid.NewString(), Value: toJson(t, map[string]any{"k": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	// the last change before the compaction, so its log is the one of the new low version
	_, err := writer.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "default",
			Key:       "key",
			Value:     toJson(t, map[string]any{"k": "v"}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(3600))},
		},
	})
	require.NoError(t, err)

	// the writer syncs its own logs into its replay log, without reading the key
	_, err = writer.GetKVs(t.Context(), []types.KVGet{{Keyspace: "default", Key: "missing"}})
	require.NoError(t, err)

	requireCompact(t, compactor, defaultCompactionConfig)

	gc := requireGarbageCollect(t, compactor)
	require.NotZero(t, gc.LogCount)

	kvs, err := writer.GetKVs(t.Context(), []types.KVGet{{Keyspace: "default", Key: "key"}})
	require.NoError(t, err)
	require.Len(t, kvs, 1)
	require.NotNil(t, kvs[0].ExpiresAt)
}
