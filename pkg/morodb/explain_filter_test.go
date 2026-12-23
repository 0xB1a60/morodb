package morodb

import (
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
	"github.com/0xB1a60/morodb/pkg/morodb/writetimestamp"
)

func TestExplainFilter(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	firstDb := dbs[0]
	secondDb := dbs[0]

	passedKeys := map[string]struct{}{}
	keys := make([]types.KVGet, 0, 100)
	for i := range 100 {
		key := "k" + strconv.Itoa(i)
		keys = append(keys, types.KVGet{
			Keyspace: "default",
			Key:      key,
		})

		if i > 20 {
			passedKeys[key] = struct{}{}
		}

		set, err := secondDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      key,
				Value: toJson(t, map[string]any{
					"n": map[string]any{
						"v": map[string]any{
							"k": i,
						},
					},
					"k2":              uuid.NewString(),
					"write_timestamp": writetimestamp.Build(),
				}),
			},
		})
		require.NoError(t, err)
		require.EqualValues(t, i+2, set.Version)
	}

	filter, err := jqf.Parse("n.v.k > 20 AND write_timestamp = " + time.Now().UTC().Format(time.DateOnly))
	require.NoError(t, err)

	kvs, err := firstDb.ExplainFilterKVs(t.Context(), *filter, keys)
	require.NoError(t, err)
	require.Len(t, kvs, 100)

	for _, kv := range kvs {
		_, ok := passedKeys[kv.Key]
		require.Equal(t, kv.Trace.Pass, ok)
	}
}

func TestWithExplainFilterReVerifyLatest(t *testing.T) {
	t.Parallel()

	require.False(t, ExplainFilterConfig{}.ReVerifyLatest)

	var cfg ExplainFilterConfig
	WithExplainFilterReVerifyLatest()(&cfg)

	require.True(t, cfg.ReVerifyLatest)
}

func TestExplainFilterKVs_WithReVerifyLatest(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	writer, reader := dbs[0], dbs[1]

	_, err := writer.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "ks", Key: "k1", Value: toJson(t, map[string]any{"n": 5})},
		{Keyspace: "ks", Key: "k2", Value: toJson(t, map[string]any{"n": 50})},
	})
	require.NoError(t, err)

	filter, err := jqf.Parse(`n > 10`)
	require.NoError(t, err)

	got, err := reader.ExplainFilterKVs(t.Context(), *filter,
		[]types.KVGet{{Keyspace: "ks", Key: "k1"}, {Keyspace: "ks", Key: "k2"}}, WithExplainFilterReVerifyLatest())

	require.NoError(t, err)
	require.Len(t, got, 2)

	pass := map[string]bool{}
	for _, kv := range got {
		pass[kv.Key] = kv.Trace.Pass
	}
	require.Equal(t, map[string]bool{"k1": false, "k2": true}, pass)
}

// `includes 2025-01-01` matches any time on that day while `not includes 2025-01-01T00:00:00Z` excludes only
// midnight, so ["2025-01-01T05:00:00Z"] satisfies both; the contradiction check ignores date-only-ness and rejects it.
func TestExplainFilter_DateOnlyIncludesWithDateTimeNotIncludes(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "k", Value: []byte(`{"reminders":["2025-01-01T05:00:00Z"]}`)},
	})
	require.NoError(t, err)

	filter, err := jqf.Parse(`reminders includes 2025-01-01 AND reminders not includes 2025-01-01T00:00:00Z`)
	require.NoError(t, err)

	kvs, err := firstDb.ExplainFilterKVs(t.Context(), *filter, []types.KVGet{{Keyspace: "default", Key: "k"}})
	require.NoError(t, err)
	require.Len(t, kvs, 1)
	require.True(t, kvs[0].Trace.Pass)
}
