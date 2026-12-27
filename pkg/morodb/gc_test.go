package morodb

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/maintenance"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func TestGC(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := make([]string, 0, 1000)
	for range 1000 {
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

	files, err := firstDb.changelogClient.FetchChangelogs(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, files, len(keys)+1)

	cleaned := requireGarbageCollect(t, firstDb)
	require.NotNil(t, cleaned)

	files, err = firstDb.changelogClient.FetchChangelogs(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, files, len(keys)+1)

	blockRes, err := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, blockRes.LogCount)
	require.NotEqualValues(t, 0, blockRes.BlockCount)
	require.False(t, blockRes.Skipped)

	cleaned = requireGarbageCollect(t, firstDb)
	require.NotNil(t, cleaned)
	require.NotEqualValues(t, 0, cleaned.LogCount)

	files, err = firstDb.changelogClient.FetchChangelogs(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, files, 1)

	for range 10 {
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

	cleaned = requireGarbageCollect(t, firstDb)
	require.NotNil(t, cleaned)

	files, err = firstDb.changelogClient.FetchChangelogs(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, files, 11)

	cleaned = requireGarbageCollect(t, firstDb)
	require.NotNil(t, cleaned)

	files, err = firstDb.changelogClient.FetchChangelogs(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, files, 11)
}

func requireGarbageCollect(t testing.TB, db *DatabaseTestImpl) *maintenance.GarbageCollectionResult {
	t.Helper()

	res, err := db.maintenanceClient.GarbageCollect(t.Context(), true)
	require.NoError(t, err)
	return res
}
