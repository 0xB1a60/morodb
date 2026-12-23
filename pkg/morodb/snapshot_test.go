package morodb

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/snapshot"
	"github.com/0xB1a60/morodb/internal/snapshotfreezer"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func TestNewSnapshotRead(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	sr, id, err := firstDb.NewSnapshotRead(t.Context())
	require.NoError(t, err)
	require.NotNil(t, id)

	require.EqualValues(t, 1, sr.MaxVersion)
}

func TestNewSnapshotFreeze(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	sr, id, err := firstDb.NewSnapshotFreeze(t.Context())
	require.NoError(t, err)
	require.NotNil(t, id)

	require.EqualValues(t, 1, sr.MaxVersion)
}

func TestNewSnapshotFreeze_CompactionAlreadyRunning(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	// released, so that getting it has to freeze it again
	_, releasedId, err := firstDb.NewSnapshotFreeze(t.Context())
	require.NoError(t, err)
	require.NoError(t, firstDb.RemoveSnapshotFreeze(t.Context(), *releasedId))

	// held for the whole test, instead of relying on a compaction still running
	_, _, finish, err := firstDb.lockerClient.StartMaintenance(t.Context(), locker.CompactionMaintenance)
	require.NoError(t, err)
	defer finish()

	sr, id, err := firstDb.NewSnapshotFreeze(t.Context())
	require.Nil(t, sr)
	require.Nil(t, id)
	require.Error(t, err)

	sr, err = firstDb.GetSnapshotFreeze(t.Context(), *releasedId)
	require.Nil(t, sr)
	require.ErrorContains(t, err, "compaction is running")
}

func TestRemoveSnapshotFreeze(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	sr, id, err := firstDb.NewSnapshotFreeze(t.Context())
	require.NoError(t, err)
	require.NotNil(t, id)

	require.EqualValues(t, 1, sr.MaxVersion)

	require.NoError(t, firstDb.RemoveSnapshotFreeze(t.Context(), *id))
	require.Error(t, firstDb.RemoveSnapshotFreeze(t.Context(), *id))
}

func TestGetSnapshotRead(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	for range 10 {
		set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace:        "default",
				Key:             uuid.NewString(),
				ExpectedVersion: new(uint64(0)),
				Value: toJson(t, map[string]any{
					"k1": uuid.NewString(),
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, set)
	}

	res, err := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.NotNil(t, res)

	sr, err := firstDb.GetSnapshotRead(t.Context(), snapshot.Encode(1, firstDb.objectStorageClient.ServerTime()))
	require.Nil(t, sr)
	require.Error(t, err)

	sr, err = firstDb.GetSnapshotRead(t.Context(), snapshot.Encode(11, time.Now().Add(time.Hour)))
	require.Nil(t, sr)
	require.Error(t, err)
}

func TestGetSnapshotFreeze(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)

	frozen, id, err := dbs[0].NewSnapshotFreeze(t.Context())
	require.NoError(t, err)

	_, err = dbs[0].SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "key", Value: toJson(t, map[string]any{"k": "v"})},
	})
	require.NoError(t, err)

	// the id contains the snapshot, so it also works on an instance that does not hold it
	for _, db := range dbs {
		sr, err := db.GetSnapshotFreeze(t.Context(), *id)
		require.NoError(t, err)
		require.Equal(t, frozen, sr)
	}
}

func TestGetSnapshotFreeze_InvalidId(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	for _, id := range []string{"", "unknown", uuid.NewString()} {
		sr, err := firstDb.GetSnapshotFreeze(t.Context(), id)
		require.ErrorContains(t, err, "invalid id")
		require.Nil(t, sr)

		dbErr, ok := errors.AsType[*Error](err)
		require.True(t, ok)
		require.True(t, dbErr.IsUser())
	}
}

func TestGetSnapshotFreeze_TooOldIsNotFrozen(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "key", Value: toJson(t, map[string]any{"k": "old", "id": uuid.NewString()})},
	})
	require.NoError(t, err)

	_, id, err := firstDb.NewSnapshotFreeze(t.Context())
	require.NoError(t, err)
	require.NoError(t, firstDb.RemoveSnapshotFreeze(t.Context(), *id))

	// the removal is applied to the locker in the background, closing applies it right away,
	// so that the compaction can go past the snapshot
	firstDb.OpenNew()

	for _, key := range []string{"key", "other"} {
		_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"k": "new", "id": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	requireCompact(t, firstDb, defaultCompactionConfig)

	sr, err := firstDb.GetSnapshotFreeze(t.Context(), *id)
	require.ErrorContains(t, err, "snapshot version is too old")
	require.Nil(t, sr)

	// the get failed, so it must not have frozen the snapshot
	require.Error(t, firstDb.RemoveSnapshotFreeze(t.Context(), *id), "a failed get left the snapshot frozen")
}

func TestSnapshotRead_ListAfterCompaction(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "key", Value: toJson(t, map[string]any{"k": "old", "id": uuid.NewString()})},
	})
	require.NoError(t, err)

	sr, id, err := firstDb.NewSnapshotRead(t.Context())
	require.NoError(t, err)

	for _, key := range []string{"key", "other"} {
		_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"k": "new", "id": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	requireCompact(t, firstDb, defaultCompactionConfig)

	// the compaction went past the snapshot
	_, err = firstDb.GetSnapshotRead(t.Context(), *id)
	require.ErrorContains(t, err, "snapshot version is too old")

	var listErr error
	for kv, err := range firstDb.ListKVs(t.Context(), "default", WithListKVSnapshot(*sr)) {
		if err != nil {
			listErr = err
			break
		}
		require.LessOrEqual(t, kv.Version, sr.MaxVersion, "key %s was written after the snapshot", kv.Key)
	}
	require.Error(t, listErr)
}

// Guards against later locker changes not being pushed right away: then only the minute ticker updates the locker,
// and it skips the update once nothing is frozen anymore. A removed snapshot freeze would stay in the shared locker
// until the instance is closed and keep blocking compaction.
func TestRemoveSnapshotFreeze_AllowsCompactionPastIt(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "key", Value: toJson(t, map[string]any{"k": "old", "id": uuid.NewString()})},
	})
	require.NoError(t, err)

	_, id, err := firstDb.NewSnapshotFreeze(t.Context())
	require.NoError(t, err)

	// let the freeze be registered in the locker
	time.Sleep(2 * time.Second)

	require.NoError(t, firstDb.RemoveSnapshotFreeze(t.Context(), *id))

	// let the removal reach the locker
	time.Sleep(5 * time.Second)

	for _, key := range []string{"key", "other"} {
		_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"k": "new", "id": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	requireCompact(t, firstDb, defaultCompactionConfig)

	// nothing is frozen, so the compaction must have gone past the removed snapshot
	_, err = firstDb.GetSnapshotRead(t.Context(), *id)
	require.ErrorContains(t, err, "snapshot version is too old", "the removed snapshot freeze still held back the compaction")
}

// Only the version range and the zone are checked, a server time in the future is accepted,
// and reads with such a snapshot treat live keys as expired.
func TestGetSnapshotRead_RejectsServerTimeInTheFuture(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "default",
			Key:       "key",
			Value:     toJson(t, map[string]any{"k": "v"}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(3600))},
		},
	})
	require.NoError(t, err)

	sr, _, err := firstDb.NewSnapshotRead(t.Context())
	require.NoError(t, err)

	future, err := firstDb.GetSnapshotRead(t.Context(), snapshot.Encode(sr.MaxVersion, time.Now().UTC().Add(24*time.Hour)))
	require.Error(t, err, "a snapshot server time in the future was accepted")

	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok)
	require.True(t, dbErr.IsUser())
	require.Nil(t, future)
}

func TestSnapshotFreeze_NewerFreezeKeepsOlderOneFrozen(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "key", Value: toJson(t, map[string]any{"k": "old", "id": uuid.NewString()})},
	})
	require.NoError(t, err)

	older, olderId, err := firstDb.NewSnapshotFreeze(t.Context())
	require.NoError(t, err)

	// let the older freeze be registered in the locker
	time.Sleep(2 * time.Second)

	for _, key := range []string{"key", "other"} {
		_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"k": "new", "id": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	newer, _, err := firstDb.NewSnapshotFreeze(t.Context())
	require.NoError(t, err)
	require.Greater(t, newer.MaxVersion, older.MaxVersion)

	// let the newer freeze reach the locker
	time.Sleep(2 * time.Second)

	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "after", Value: toJson(t, map[string]any{"k": "after", "id": uuid.NewString()})},
	})
	require.NoError(t, err)

	_, err = firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)

	// both freezes are still held, so the compaction must not have gone past the older one
	sr, err := firstDb.GetSnapshotFreeze(t.Context(), *olderId)
	require.NoError(t, err, "the older snapshot freeze is no longer protected from the compaction")
	require.Equal(t, older.MaxVersion, sr.MaxVersion)
}

func TestSnapshotFreeze_KeyExpiredAfterSnapshotSurvivesCompaction(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "default",
			Key:       "key",
			Value:     toJson(t, map[string]any{"id": uuid.NewString(), "other": uuid.NewString()}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(2))},
		},
	})
	require.NoError(t, err)

	// the log of the last compacted version is still read, so the expiring key must be in an older one to be read
	// from the blocks only
	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "other", Value: toJson(t, map[string]any{"id": uuid.NewString()})},
	})
	require.NoError(t, err)

	sr, id, err := firstDb.NewSnapshotFreeze(t.Context())
	require.NoError(t, err)

	// let the freeze be registered in the locker and the key expire
	time.Sleep(4 * time.Second)

	keys := listKeys(t, firstDb, WithListKVSnapshot(*sr))
	require.Equal(t, []string{"key", "other"}, keys, "the key expired after the snapshot, so the snapshot must see it")

	requireCompact(t, firstDb, defaultCompactionConfig)

	// the freeze kept the compaction from going past the snapshot
	_, err = firstDb.GetSnapshotRead(t.Context(), *id)
	require.NoError(t, err)

	keys = listKeys(t, firstDb, WithListKVSnapshot(*sr))
	require.Equal(t, []string{"key", "other"}, keys, "the compaction dropped a key the snapshot still sees")
}

// A plain snapshot read holds nothing on the server. When no write comes after it, a compaction lands exactly on its
// version, so the version check still passes, but the compaction removed the keys that expired before it, including
// the ones the snapshot still sees. The snapshot has to be rejected instead of returning a different result.
func TestSnapshotRead_CompactionAfterSnapshotInvalidatesIt(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "default",
			Key:       "key",
			Value:     toJson(t, map[string]any{"id": uuid.NewString(), "other": uuid.NewString()}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(2))},
		},
	})
	require.NoError(t, err)

	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "other", Value: toJson(t, map[string]any{"id": uuid.NewString()})},
	})
	require.NoError(t, err)

	sr, id, err := firstDb.NewSnapshotRead(t.Context())
	require.NoError(t, err)

	// let the key expire, the snapshot still sees it
	time.Sleep(4 * time.Second)

	keys := listKeys(t, firstDb, WithListKVSnapshot(*sr))
	require.Equal(t, []string{"key", "other"}, keys)

	// no write after the snapshot, the compaction ends exactly on its version
	requireCompact(t, firstDb, defaultCompactionConfig)

	_, err = firstDb.GetSnapshotRead(t.Context(), *id)
	require.Error(t, err, "the snapshot is still valid after the compaction removed a key it sees")

	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok, "expected a user error, got: %v", err)
	require.True(t, dbErr.IsUser())

	var listErr error
	for _, err := range firstDb.ListKVs(t.Context(), "default", WithListKVSnapshot(*sr)) {
		listErr = err
		break
	}
	require.Error(t, listErr, "a listing with the invalid snapshot did not fail")
}

func TestSnapshotFreeze_GetKeepsFreezeAlive(t *testing.T) {
	t.Parallel()

	opened, err := Open(t.Context(), ObjectStorageConfig{},
		WithDataDirectory(t.TempDir()),
		WithPeriodicSyncer(PeriodicSyncerConfig{Enabled: false}),
		WithSnapshotFreeze(SnapshotFreezeConfig{ExpireDuration: time.Minute}),
		withCustomObjectStorageClient(NewMemoryObjectStorage(false)))
	require.NoError(t, err)
	db := opened.(*DatabaseImpl)
	defer func() {
		require.NoError(t, db.Close(context.Background()))
	}()

	_, err = db.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      "key",
			Value:    toJson(t, map[string]any{"id": uuid.NewString()}),
		},
	})
	require.NoError(t, err)

	_, freezeId, err := db.NewSnapshotFreeze(t.Context())
	require.NoError(t, err)

	// the freeze is used every 10 seconds, well within its 1 minute expire duration
	for range 5 {
		time.Sleep(10 * time.Second)

		_, err = db.GetSnapshotFreeze(t.Context(), *freezeId)
		require.NoError(t, err)
	}

	// the last use was 10 seconds ago, so the freeze must still be alive for another 50 seconds
	time.Sleep(20 * time.Second)

	_, err = db.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      "key",
			Value:    toJson(t, map[string]any{"id": uuid.NewString()}),
		},
	})
	require.NoError(t, err)

	_, err = db.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)

	_, err = db.GetSnapshotFreeze(t.Context(), *freezeId)
	require.NoError(t, err, "the snapshot freeze expired while it was still in use")
}

func TestSnapshotFreeze_NewFreezeDropsExpiredFreezeRightAway(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	freezer := snapshotfreezer.New(firstDb.lockerClient, time.Second)
	defer freezer.Close()

	serverTime := firstDb.objectStorageClient.ServerTime()

	expired, err := freezer.Add(t.Context(), 1, serverTime)
	require.NoError(t, err)

	// past the expire duration of the first freeze, well before the 5 second ticker that its invoke started
	time.Sleep(1500 * time.Millisecond)

	_, err = freezer.Add(t.Context(), 2, serverTime)
	require.NoError(t, err)

	time.Sleep(time.Second)

	require.Error(t, freezer.Remove(expired.Id), "the expired freeze was not dropped when a new freeze was added")
}
