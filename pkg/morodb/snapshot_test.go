package morodb

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bytedance/sonic/decoder"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/snapshotfreezer"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func newFrozenSnapshot(t testing.TB, db Database) types.SnapshotRead {
	t.Helper()

	sr, err := db.NewSnapshot(t.Context())
	require.NoError(t, err)
	require.NoError(t, db.FreezeSnapshot(t.Context(), *sr))
	return *sr
}

func requireUserErr(t testing.TB, err error) {
	t.Helper()

	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok, "expected a user error, got: %v", err)
	require.True(t, dbErr.IsUser())
}

// listErr returns the error of a listing from the snapshot
func listErr(t testing.TB, db Database, sr types.SnapshotRead) error {
	t.Helper()

	for _, err := range db.ListKVs(t.Context(), "default", WithListKVSnapshot(sr)) {
		if err != nil {
			return err
		}
	}
	return nil
}

func TestNewSnapshot(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	sr, err := firstDb.NewSnapshot(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, sr.Version())

	other, err := firstDb.NewSnapshot(t.Context())
	require.NoError(t, err)
	require.NotEqual(t, sr, other)
}

func TestSnapshot_Zero(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	for _, err := range []error{
		firstDb.FreezeSnapshot(t.Context(), types.SnapshotRead{}),
		firstDb.RemoveSnapshotFreeze(t.Context(), types.SnapshotRead{}),
		listErr(t, firstDb, types.SnapshotRead{}),
	} {
		require.ErrorIs(t, err, types.ErrInvalidSnapshot)
		requireUserErr(t, err)
	}
}

func TestFreezeSnapshot_CompactionAlreadyRunning(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	sr, err := firstDb.NewSnapshot(t.Context())
	require.NoError(t, err)

	// held for the whole test, instead of relying on a compaction still running
	_, _, finish, err := firstDb.lockerClient.StartMaintenance(t.Context(), locker.CompactionMaintenance)
	require.NoError(t, err)
	defer finish()

	err = firstDb.FreezeSnapshot(t.Context(), *sr)
	require.ErrorContains(t, err, "compaction is running")
	requireUserErr(t, err)

	require.ErrorIs(t, firstDb.RemoveSnapshotFreeze(t.Context(), *sr), snapshotfreezer.ErrNotFound)
}

func TestRemoveSnapshotFreeze(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	sr := newFrozenSnapshot(t, firstDb)

	// a copy from text shares the freeze
	text, err := types.EncodeSnapshotRead(sr)
	require.NoError(t, err)
	restored, err := types.DecodeSnapshotRead(text)
	require.NoError(t, err)

	require.NoError(t, firstDb.RemoveSnapshotFreeze(t.Context(), *restored))

	err = firstDb.RemoveSnapshotFreeze(t.Context(), sr)
	require.ErrorIs(t, err, snapshotfreezer.ErrNotFound)
	requireUserErr(t, err)
}

func TestSnapshot_OutOfRange(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	for range 10 {
		_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: uuid.NewString(), Value: toJson(t, map[string]any{"k1": uuid.NewString()})},
		})
		require.NoError(t, err)
	}
	requireCompact(t, firstDb, defaultCompactionConfig)

	serverTime := firstDb.objectStorageClient.ServerTime()
	version := requireSync(t, firstDb).Version

	for _, tc := range []struct {
		name     string
		snapshot types.SnapshotRead
		expected string
		tooOld   bool
	}{
		{"old version", types.NewSnapshotRead(1, serverTime), "snapshot is too old, version", true},
		{"old server time", types.NewSnapshotRead(version, serverTime.Add(-time.Hour)), "snapshot is too old, a compaction", true},
		{"future version", types.NewSnapshotRead(version+1, serverTime), "too far advanced", false},
		{"future server time", types.NewSnapshotRead(version, time.Now().Add(24*time.Hour)), "in the future", false},
	} {
		for _, err := range []error{
			listErr(t, firstDb, tc.snapshot),
			firstDb.FreezeSnapshot(t.Context(), tc.snapshot),
		} {
			require.ErrorContains(t, err, tc.expected, tc.name)
			require.Equal(t, tc.tooOld, errors.Is(err, ErrSnapshotTooOld), tc.name)
			requireUserErr(t, err)
		}

		// it failed, so it must not have frozen the snapshot
		require.ErrorIs(t, firstDb.RemoveSnapshotFreeze(t.Context(), tc.snapshot), snapshotfreezer.ErrNotFound, tc.name)
	}
}

func TestFreezeSnapshot_OtherInstance(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)

	sr := newFrozenSnapshot(t, dbs[0])

	_, err := dbs[0].SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "key", Value: toJson(t, map[string]any{"k": "v"})},
	})
	require.NoError(t, err)

	// reading does not freeze it on the other instance
	require.Empty(t, listKeys(t, dbs[1], WithListKVSnapshot(sr)))
	require.ErrorIs(t, dbs[1].RemoveSnapshotFreeze(t.Context(), sr), snapshotfreezer.ErrNotFound)

	require.NoError(t, dbs[1].FreezeSnapshot(t.Context(), sr))
	for _, db := range dbs {
		require.NoError(t, db.RemoveSnapshotFreeze(t.Context(), sr))
	}
}

// A rejected snapshot is frozen until it is validated. While another freeze is held, the locker must go back to
// the point of that one, otherwise the compaction would be held back at the rejected snapshot.
func TestFreezeSnapshot_TooOldDoesNotHoldBackCompaction(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	write := func() {
		for _, key := range []string{"key", "other"} {
			_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
				{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"id": uuid.NewString()})},
			})
			require.NoError(t, err)
		}
	}

	write()
	old, err := firstDb.NewSnapshot(t.Context())
	require.NoError(t, err)
	write()
	requireCompact(t, firstDb, defaultCompactionConfig)

	held := newFrozenSnapshot(t, firstDb)
	// let the refresh of the held freeze run
	time.Sleep(time.Second)

	err = firstDb.FreezeSnapshot(t.Context(), *old)
	require.ErrorIs(t, err, ErrSnapshotTooOld)
	require.ErrorIs(t, firstDb.RemoveSnapshotFreeze(t.Context(), *old), snapshotfreezer.ErrNotFound)

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		body, err := firstDb.objectStorageClient.GetObject(t.Context(), "locker.json")
		if !assert.NoError(c, err) {
			return
		}
		defer func() {
			assert.NoError(c, body.Body.Close())
		}()

		var l locker.Locker
		if assert.NoError(c, decoder.NewStreamDecoder(body.Body).Decode(&l)) && assert.Len(c, l.SnapshotFreezes, 1) {
			for _, freeze := range l.SnapshotFreezes {
				assert.Equal(c, held.Version(), freeze.Version)
			}
		}
	}, 10*time.Second, 200*time.Millisecond)
}

func TestSnapshot_TooOldAfterCompaction(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "key", Value: toJson(t, map[string]any{"k": "old", "id": uuid.NewString()})},
	})
	require.NoError(t, err)

	sr, err := firstDb.NewSnapshot(t.Context())
	require.NoError(t, err)

	for _, key := range []string{"key", "other"} {
		_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"k": "new", "id": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	// between creating the snapshot and freezing it
	requireCompact(t, firstDb, defaultCompactionConfig)

	require.ErrorIs(t, firstDb.FreezeSnapshot(t.Context(), *sr), ErrSnapshotTooOld)
	require.ErrorIs(t, firstDb.RemoveSnapshotFreeze(t.Context(), *sr), snapshotfreezer.ErrNotFound,
		"a failed freeze left the snapshot frozen")
	require.ErrorIs(t, listErr(t, firstDb, *sr), ErrSnapshotTooOld)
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

	sr := newFrozenSnapshot(t, firstDb)

	// let the freeze be registered in the locker
	time.Sleep(2 * time.Second)

	require.NoError(t, firstDb.RemoveSnapshotFreeze(t.Context(), sr))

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
	require.ErrorIs(t, listErr(t, firstDb, sr), ErrSnapshotTooOld, "the removed snapshot freeze still held back the compaction")
}

func TestSnapshotFreeze_NewerFreezeKeepsOlderOneFrozen(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "key", Value: toJson(t, map[string]any{"k": "old", "id": uuid.NewString()})},
	})
	require.NoError(t, err)

	older := newFrozenSnapshot(t, firstDb)

	// let the older freeze be registered in the locker
	time.Sleep(2 * time.Second)

	for _, key := range []string{"key", "other"} {
		_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"k": "new", "id": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	newer := newFrozenSnapshot(t, firstDb)
	require.Greater(t, newer.Version(), older.Version())

	// let the newer freeze reach the locker
	time.Sleep(2 * time.Second)

	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "after", Value: toJson(t, map[string]any{"k": "after", "id": uuid.NewString()})},
	})
	require.NoError(t, err)

	_, err = firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)

	// both freezes are still held, so the compaction must not have gone past the older one
	require.NoError(t, firstDb.FreezeSnapshot(t.Context(), older),
		"the older snapshot freeze is no longer protected from the compaction")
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

	sr := newFrozenSnapshot(t, firstDb)

	// let the freeze be registered in the locker and the key expire
	time.Sleep(4 * time.Second)

	keys := listKeys(t, firstDb, WithListKVSnapshot(sr))
	require.Equal(t, []string{"key", "other"}, keys, "the key expired after the snapshot, so the snapshot must see it")

	requireCompact(t, firstDb, defaultCompactionConfig)

	// the freeze kept the compaction from going past the snapshot
	require.NoError(t, firstDb.FreezeSnapshot(t.Context(), sr))

	keys = listKeys(t, firstDb, WithListKVSnapshot(sr))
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

	sr, err := firstDb.NewSnapshot(t.Context())
	require.NoError(t, err)

	// let the key expire, the snapshot still sees it
	time.Sleep(4 * time.Second)

	keys := listKeys(t, firstDb, WithListKVSnapshot(*sr))
	require.Equal(t, []string{"key", "other"}, keys)

	// no write after the snapshot, the compaction ends exactly on its version
	requireCompact(t, firstDb, defaultCompactionConfig)

	require.ErrorIs(t, firstDb.FreezeSnapshot(t.Context(), *sr), ErrSnapshotTooOld,
		"the snapshot is still valid after the compaction removed a key it sees")
	require.ErrorIs(t, listErr(t, firstDb, *sr), ErrSnapshotTooOld,
		"a listing with the invalid snapshot did not fail")
}

func TestFreezeSnapshot_ExtendsFreeze(t *testing.T) {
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

	sr := newFrozenSnapshot(t, db)

	// the freeze is extended every 10 seconds, well within its 1 minute expire duration
	for range 5 {
		time.Sleep(10 * time.Second)

		require.NoError(t, db.FreezeSnapshot(t.Context(), sr))
	}

	// the last extension was 10 seconds ago, so the freeze must still be alive for another 50 seconds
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

	require.NoError(t, db.FreezeSnapshot(t.Context(), sr), "the snapshot freeze expired while it was still in use")
}

func TestSnapshotFreeze_NewFreezeDropsExpiredFreezeRightAway(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	freezer := snapshotfreezer.New(firstDb.lockerClient, time.Second)
	defer freezer.Close()

	serverTime := firstDb.objectStorageClient.ServerTime()

	expired := types.NewSnapshotRead(1, serverTime)
	_, err := freezer.Freeze(t.Context(), expired)
	require.NoError(t, err)

	// past the expire duration of the first freeze, well before the 5 second ticker that its invoke started
	time.Sleep(1500 * time.Millisecond)

	_, err = freezer.Freeze(t.Context(), types.NewSnapshotRead(2, serverTime))
	require.NoError(t, err)

	time.Sleep(time.Second)

	require.Error(t, freezer.Remove(expired.Id()), "the expired freeze was not dropped when a new freeze was added")
}

func TestListKVs_DoesNotExtendFreeze(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	// the smallest expire duration that can be configured is a minute
	const expireDuration = 3 * time.Second
	firstDb.snapshotFreezerClient.Close()
	firstDb.snapshotFreezerClient = snapshotfreezer.New(firstDb.lockerClient, expireDuration)

	sr := newFrozenSnapshot(t, firstDb)

	// expired freezes are dropped every 5 seconds
	deadline := time.Now().Add(expireDuration + 6*time.Second)
	for time.Now().Before(deadline) {
		require.NoError(t, listErr(t, firstDb, sr))
		time.Sleep(500 * time.Millisecond)
	}
	require.ErrorIs(t, firstDb.RemoveSnapshotFreeze(t.Context(), sr), snapshotfreezer.ErrNotFound,
		"listing extended the freeze")

	// no compaction ran, so an expired freeze can be acquired again
	require.NoError(t, firstDb.FreezeSnapshot(t.Context(), sr))
	require.NoError(t, firstDb.RemoveSnapshotFreeze(t.Context(), sr))
}
