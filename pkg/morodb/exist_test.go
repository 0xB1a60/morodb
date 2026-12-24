package morodb

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func TestExist_Empty(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.ExistKVs(t.Context(), []types.KVGet{})
	require.Error(t, err)

	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok)
	require.True(t, dbErr.IsUser())
}

func TestExist(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 10)
	firstDb := dbs[0]

	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      "k1",
			Value: toJson(t, map[string]any{
				"key":                       "value",
				"keyxxxxxxxxxxxxxxxxxxxxxx": "valuexxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			}),
		},
		{
			Keyspace: "dv",
			Key:      "k2",
			Value: toJson(t, map[string]any{
				"k": "v",
			}),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)
	require.EqualValues(t, 2, set.Version)

	verify := func() {
		for _, db := range dbs {
			kvs, existErr := db.ExistKVs(t.Context(), []types.KVGet{
				{
					Keyspace: "default",
					Key:      "k1",
				},
				{
					Keyspace: "default",
					Key:      "k2",
				},
				{
					Keyspace: "dv",
					Key:      "k2",
				},
			})
			require.NoError(t, existErr)
			require.Len(t, kvs, 2)

			for _, kv := range kvs {
				switch kv.Keyspace {
				case "dv":
					require.Equal(t, "k2", kv.Key)
					require.EqualValues(t, 2, kv.Version)
				case "default":
					require.Equal(t, "k1", kv.Key)
					require.EqualValues(t, 2, kv.Version)
				default:
					require.Fail(t, "unexpected kv", kv.Key, kv.Keyspace)
				}
			}
		}
	}

	verify()

	bRes, err := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, bRes.LogCount)
	require.NotEqualValues(t, 0, bRes.BlockCount)
	require.False(t, bRes.Skipped)

	verify()
}

func TestWithExistReVerifyLatest(t *testing.T) {
	t.Parallel()

	require.False(t, ExistConfig{}.ReVerifyLatest)

	var cfg ExistConfig
	WithExistReVerifyLatest()(&cfg)

	require.True(t, cfg.ReVerifyLatest)
}

func TestExistKVs_WithReVerifyLatest(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	writer, reader := dbs[0], dbs[1]

	_, err := writer.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "ks", Key: "k1", Value: toJson(t, map[string]any{"n": 5})},
		{Keyspace: "ks", Key: "k2", Value: toJson(t, map[string]any{"n": 50})},
	})
	require.NoError(t, err)

	got, err := reader.ExistKVs(t.Context(),
		[]types.KVGet{{Keyspace: "ks", Key: "k1"}, {Keyspace: "ks", Key: "k2"}}, WithExistReVerifyLatest())

	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, "k1", got[0].Key)
	require.Equal(t, "k2", got[1].Key)
}
