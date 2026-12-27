package morodb

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func requireClosedUserError(t *testing.T, err error) {
	t.Helper()

	require.Error(t, err)
	require.ErrorIs(t, err, ErrClosed)

	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok)
	require.True(t, dbErr.IsUser())
}

func TestCompact_SkipsWhenContentIsSmall(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	cfg := defaultCompactionConfig
	cfg.MinSize = 64 * 1024 * 1024

	res, err := firstDb.maintenanceClient.Compact(t.Context(), cfg)
	require.NoError(t, err)
	require.True(t, res.Skipped, "empty database")

	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "k1", Value: toJson(t, map[string]any{"a": "b"})},
	})
	require.NoError(t, err)

	res, err = firstDb.maintenanceClient.Compact(t.Context(), cfg)
	require.NoError(t, err)
	require.True(t, res.Skipped)
	require.EqualValues(t, 0, res.LogCount)
	require.EqualValues(t, 0, res.BlockCount)
}

func TestGarbageCollect_SkipsWithOnlyLiveData(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	require.True(t, requireGarbageCollect(t, firstDb).Skipped, "empty database")

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "k1", Value: toJson(t, map[string]any{"a": "b"})},
	})
	require.NoError(t, err)

	require.True(t, requireGarbageCollect(t, firstDb).Skipped)
}

// openWithMaintenance opens a database in a synctest bubble, where the intervals of the maintenance pass instantly
func openWithMaintenance(t *testing.T, storage objectstorage.Client, cfg MaintenanceConfig) *DatabaseImpl {
	t.Helper()

	db, err := Open(t.Context(), ObjectStorageConfig{},
		WithDataDirectory(t.TempDir()),
		WithPeriodicSyncer(PeriodicSyncerConfig{Enabled: false}),
		WithMaintenance(cfg),
		withCustomObjectStorageClient(storage))
	require.NoError(t, err)

	impl := db.(*DatabaseImpl)
	// the bubble needs every goroutine to exit, also when the test fails
	t.Cleanup(func() {
		if !impl.closed.Load() {
			require.NoError(t, impl.Close(context.Background()))
		}
	})
	return impl
}

// setAndChangeSettings writes to db and changes its settings, so the next compaction is not skipped even though the
// content is below the min size
func setAndChangeSettings(t *testing.T, db *DatabaseImpl) {
	t.Helper()

	for range 5 {
		_, err := db.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: uuid.NewString(), Value: toJson(t, map[string]any{"a": "b"})},
		})
		require.NoError(t, err)
	}

	_, err := db.SetSettings(t.Context(), WithSettingCompression(false))
	require.NoError(t, err)
}

func countLogs(t *testing.T, storage objectstorage.Client) int {
	t.Helper()

	// the directory of the logs, taken from the path of one of them
	prefix, _, ok := strings.Cut(changelog.LogPath(1), "/")
	require.True(t, ok)

	count := 0
	for _, err := range storage.ListObjects(t.Context(), objectstorage.ListObjectsOptions{Prefix: new(prefix + "/")}) {
		require.NoError(t, err)
		count++
	}
	return count
}

func blockVersion(t *testing.T, db *DatabaseImpl) uint64 {
	t.Helper()

	sm, err := db.changelogClient.Sync()
	require.NoError(t, err)
	return sm.BlockVersion
}

func TestMaintenance_CompactsAndCollectsGarbage(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		storage := NewMemoryObjectStorage(false)
		db := openWithMaintenance(t, storage, validMaintenanceConfig())

		setAndChangeSettings(t, db)
		blockVersionBefore := blockVersion(t, db)
		logsBefore := countLogs(t, storage)

		time.Sleep(4 * time.Minute)
		require.Equal(t, blockVersionBefore, blockVersion(t, db), "compacted before the interval")

		time.Sleep(2 * time.Minute)
		require.Greater(t, blockVersion(t, db), blockVersionBefore, "not compacted after the interval")
		require.Greater(t, countLogs(t, storage), logsBefore, "logs removed before the wait of the garbage collection")

		// far before the garbage collection interval, so it was started by the compaction
		time.Sleep(10 * time.Minute)
		require.Less(t, countLogs(t, storage), logsBefore, "logs not removed")
	})
}

func TestMaintenance_CollectsGarbageOnItsInterval(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		storage := NewMemoryObjectStorage(false)
		db := openWithMaintenance(t, storage, validMaintenanceConfig())

		setAndChangeSettings(t, db)
		// compacted outside the scheduler, whose own compactions are then skipped
		_, err := db.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
		require.NoError(t, err)
		logs := countLogs(t, storage)

		time.Sleep(59 * time.Minute)
		require.Equal(t, logs, countLogs(t, storage))

		time.Sleep(12 * time.Minute)
		require.Less(t, countLogs(t, storage), logs)
	})
}

func TestMaintenance_RemovesStaleLock(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		storage := NewMemoryObjectStorage(false)

		stale := `{"compaction":{"owned_by":"gone","generation":"gone","type":"compaction"}}`
		require.NoError(t, storage.PutObject(t.Context(), "locker.json", strings.NewReader(stale), uint64(len(stale)),
			objectstorage.PutObjectOptions{}))

		db := openWithMaintenance(t, storage, validMaintenanceConfig())

		time.Sleep(14 * time.Minute)
		_, err := db.maintenanceClient.GarbageCollect(t.Context(), true)
		require.ErrorIs(t, err, locker.ErrMaintenanceAlreadyRunning)

		time.Sleep(2 * time.Minute)
		_, err = db.maintenanceClient.GarbageCollect(t.Context(), true)
		require.NoError(t, err)
	})
}

func TestMaintenance_Disabled(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		db := openWithMaintenance(t, NewMemoryObjectStorage(false), MaintenanceConfig{})

		setAndChangeSettings(t, db)
		blockVersionBefore := blockVersion(t, db)

		time.Sleep(24 * time.Hour)
		require.Equal(t, blockVersionBefore, blockVersion(t, db))
	})
}

func TestClose_StopsRunningGarbageCollection(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		storage := NewMemoryObjectStorage(false)
		db := openWithMaintenance(t, storage, validMaintenanceConfig())

		setAndChangeSettings(t, db)
		logsBefore := countLogs(t, storage)

		// the compaction ran, and the garbage collection waits while it holds the maintenance lock
		time.Sleep(6 * time.Minute)
		_, err := db.maintenanceClient.GarbageCollect(t.Context(), true)
		require.ErrorIs(t, err, locker.ErrMaintenanceAlreadyRunning)

		start := time.Now()
		require.NoError(t, db.Close(context.Background()))
		require.Less(t, time.Since(start), time.Second, "Close waited for the garbage collection to finish")
		require.Greater(t, countLogs(t, storage), logsBefore, "Close did not stop the garbage collection")

		// the lock was released
		other := openWithMaintenance(t, storage, MaintenanceConfig{})
		_, err = other.maintenanceClient.GarbageCollect(t.Context(), true)
		require.NoError(t, err)
	})
}

func TestClose_WhileCompactionIsRunning(t *testing.T) {
	t.Parallel()

	// the compaction starts at the same moment as the close, so every attempt cancels it at another point
	for range 20 {
		synctest.Test(t, func(t *testing.T) {
			storage := NewMemoryObjectStorage(false)
			db := openWithMaintenance(t, storage, validMaintenanceConfig())
			setAndChangeSettings(t, db)

			time.Sleep(validMaintenanceConfig().CompactionInterval)
			require.NoError(t, db.Close(context.Background()))

			// the lock was released, and nothing was lost
			other := openWithMaintenance(t, storage, MaintenanceConfig{})
			_, err := other.maintenanceClient.GarbageCollect(t.Context(), true)
			require.NoError(t, err)

			count := 0
			for _, err := range other.ListKVs(t.Context(), "default") {
				require.NoError(t, err)
				count++
			}
			require.Equal(t, 5, count)
		})
	}
}
