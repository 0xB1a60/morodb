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

func TestGarbageCollect_DoesNotRequestEveryLog(t *testing.T) {
	t.Parallel()

	storage := NewMemoryObjectStorage(false)
	db := openWithMaintenance(t, storage, MaintenanceConfig{Enabled: false})

	const logCount = 100
	writeLogs := func() {
		for range logCount {
			_, err := db.SetKVs(t.Context(), []types.KVSet{
				{Keyspace: "default", Key: uuid.NewString(), Value: toJson(t, map[string]any{"a": "b"})},
			})
			require.NoError(t, err)
		}
	}

	collect := func() *maintenance.GarbageCollectionResult {
		statsBefore := storage.statObjectCounter.Load()

		res, err := db.maintenanceClient.GarbageCollect(t.Context(), true)
		require.NoError(t, err)

		// only the syncs check for a next log
		require.LessOrEqual(t, storage.statObjectCounter.Load()-statsBefore, uint64(2))
		return res
	}

	writeLogs()
	require.True(t, collect().Skipped, "nothing is compacted yet")

	compacted, err := db.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.False(t, compacted.Skipped)

	// newer than the compaction, they must be kept
	writeLogs()

	// the written logs and the first one, created with the database
	require.EqualValues(t, logCount+1, collect().LogCount)
	// the compaction log and the ones after it
	require.Equal(t, logCount+1, countLogs(t, storage))
}
