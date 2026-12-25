package morodb

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func nextWatchResult(t *testing.T, watch <-chan types.WatchResult) types.WatchResult {
	t.Helper()

	select {
	case result, open := <-watch:
		require.True(t, open)
		require.NoError(t, result.Err)
		return result
	case <-time.After(2 * time.Minute):
		require.FailNow(t, "did not receive a result")
		return types.WatchResult{}
	}
}

// snapshotOfWatch returns the first snapshot of a watch of the keys, which has ended
func snapshotOfWatch(t *testing.T, db *DatabaseTestImpl, keys ...string) types.SnapshotRead {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	watch, err := db.WatchKVs(ctx, types.WatchSpecificKeys(defaultKeys(keys...)), WithWatchIncludeInitial())
	require.NoError(t, err)

	result := nextWatchResult(t, watch)
	require.NotNil(t, result.Snapshot)
	return *result.Snapshot
}

func defaultKeys(keys ...string) []types.KVGet {
	return lo.Map(keys, func(key string, _ int) types.KVGet {
		return types.KVGet{Keyspace: "default", Key: key}
	})
}

// waitForExpiry waits until the keys set with setExpiringKeys have expired
func waitForExpiry(ttl uint64) {
	time.Sleep(time.Duration(ttlSeconds(ttl)+2) * time.Second)
}

func resumeErrOf(t *testing.T, db *DatabaseTestImpl, snapshot types.SnapshotRead, keys ...string) error {
	t.Helper()

	_, err := db.WatchKVs(t.Context(), types.WatchSpecificKeys(defaultKeys(keys...)), WithWatchSnapshot(snapshot))
	require.Error(t, err)
	requireUserErr(t, err)
	return err
}

// every watch takes one result and is resumed from it on the other instance
func TestWatchResume_DoesNotRepeatOrMissChanges(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	snapshot := snapshotOfWatch(t, dbs[0], "counter")

	const writes = 200

	g, gCtx := errgroup.WithContext(t.Context())
	g.Go(func() error {
		for i := range writes {
			if _, err := dbs[0].SetKVs(gCtx, []types.KVSet{
				{Keyspace: "default", Key: "counter", Value: []byte(`{"i":` + strconv.Itoa(i) + `}`)},
			}); err != nil {
				return err
			}
		}
		return nil
	})

	last := -1
	for i := 0; last != writes-1; i++ {
		// as a consumer that stores it
		text, err := types.EncodeSnapshotRead(snapshot)
		require.NoError(t, err)
		stored, err := types.DecodeSnapshotRead(text)
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(t.Context())
		watch, err := dbs[i%2].WatchKVs(ctx, types.WatchSpecificKeys(defaultKeys("counter")), WithWatchSnapshot(*stored))
		require.NoError(t, err)

		result := nextWatchResult(t, watch)
		for _, kv := range result.Values {
			got := fromJson[map[string]int](t, kv.Value)["i"]
			require.Equal(t, last+1, got, "a change was missed or repeated")
			last = got
		}
		snapshot = *result.Snapshot
		cancel()
	}
	require.NoError(t, g.Wait())
}

func TestWatchResume_AfterBeingTooSlow(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1, WithTestOpenOptions(WithWatcher(WatcherConfig{PullInterval: 5 * time.Second, SendTimeout: time.Second, IdleSnapshotInterval: 5 * time.Minute})))[0]

	watch := watchDefaultKeys(t, db, []string{"key"}, WithWatchIncludeInitial())
	snapshot := nextWatchResult(t, watch).Snapshot

	versions := make([]uint64, 0, 3)
	for range 3 {
		versions = append(versions, setExpiringKeys(t, db, 0, "key"))
	}
	time.Sleep(5 * time.Second)
	require.Equal(t, types.WatchResult{Err: ErrCannotKeepUp}, <-watch)

	// all of them are sent at once
	result := nextWatchResult(t, watchDefaultKeys(t, db, []string{"key"}, WithWatchSnapshot(*snapshot)))
	require.Equal(t, versions, lo.Map(result.Values, func(kv types.WatchedKV, _ int) uint64 { return kv.Version }))
	require.Equal(t, versions[2], result.Snapshot.Version())
}

func TestWatchResume_ExpiredKeys(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	keys := []string{"known", "missed", "set again", "already expired", "alive"}

	setExpiringKeys(t, db, 1, "already expired")
	waitForExpiry(1)
	known := setExpiringKeys(t, db, 5, "known", "set again")
	alive := setExpiringKeys(t, db, 3600, "alive")
	snapshot := snapshotOfWatch(t, db, keys...)

	missed := setExpiringKeys(t, db, 1, "missed")
	waitForExpiry(5)
	setAgain := setExpiringKeys(t, db, 0, "set again")

	watch := watchDefaultKeys(t, db, keys, WithWatchSnapshot(snapshot))
	result := nextWatchResult(t, watch)
	require.Len(t, result.Values, 3)
	require.Contains(t, result.Values, deletedKV("missed", missed))
	require.Contains(t, result.Values, deletedKV("known", known))

	kv, ok := lo.Find(result.Values, func(kv types.WatchedKV) bool { return kv.Key == "set again" })
	require.True(t, ok)
	require.False(t, kv.IsDeleted)
	require.Equal(t, setAgain, kv.Version)

	// nothing is sent again when resuming from the result
	resumed := watchDefaultKeys(t, db, keys, WithWatchSnapshot(*result.Snapshot))
	requireNoChange(t, resumed, 7*time.Second)
	requireNoChange(t, watch, 0)

	require.Greater(t, alive, known)
}

func TestWatchResume_KeyExpiresAfterResuming(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	version := setExpiringKeys(t, db, 6, "key")
	snapshot := snapshotOfWatch(t, db, "key")

	// other watches of the key are not told twice
	other := watchDefaultKeys(t, db, []string{"key"})
	watch := watchDefaultKeys(t, db, []string{"key"}, WithWatchSnapshot(snapshot))
	for _, ch := range []<-chan types.WatchResult{watch, other} {
		require.Equal(t, []types.WatchedKV{deletedKV("key", version)}, nextWatchValues(t, ch))
	}

	repeated := watchDefaultKeys(t, db, []string{"key"}, WithWatchSnapshot(snapshot))
	require.Equal(t, []types.WatchedKV{deletedKV("key", version)}, nextWatchValues(t, repeated))
	requireNoChange(t, other, 7*time.Second)
}

// the consumer has left and froze nothing, so the compaction goes past its snapshot
func TestWatchResume_TooOldAfterCompaction(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1, WithTestOpenOptions(WithWatcher(WatcherConfig{PullInterval: 200 * time.Millisecond, SendTimeout: 5 * time.Second, IdleSnapshotInterval: 5 * time.Minute})))[0]
	setExpiringKeys(t, db, 0, "key", "other")
	snapshot := snapshotOfWatch(t, db, "key")

	// let the watch be removed from the locker
	time.Sleep(3 * time.Second)

	// the watched key is not changed
	for range 3 {
		setExpiringKeys(t, db, 0, "other")
	}
	requireCompact(t, db, defaultCompactionConfig)

	sm := requireSync(t, db)
	require.Greater(t, sm.LowVersion, snapshot.Version(), "the compaction was held back")
	require.ErrorIs(t, resumeErrOf(t, db, snapshot, "key"), ErrSnapshotTooOld)

	// the changes are there, but the keys that expired after its time could be removed
	early := types.NewSnapshotRead(sm.Version, sm.ExpiredBefore.Add(-time.Second))
	require.ErrorIs(t, resumeErrOf(t, db, early, "key"), ErrSnapshotTooOld)

	// the resync
	require.Len(t, nextWatchValues(t, watchDefaultKeys(t, db, []string{"key"}, WithWatchIncludeInitial())), 1)
}

func TestWatchResume_FrozenSnapshotAfterCompaction(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	db := dbs[0]

	setExpiringKeys(t, db, 0, "a", "b")
	expiring := setExpiringKeys(t, db, 6, "expiring")
	snapshot := snapshotOfWatch(t, db, "a", "expiring")
	require.NoError(t, db.FreezeSnapshot(t.Context(), snapshot))

	changed := setExpiringKeys(t, db, 0, "a")
	setExpiringKeys(t, db, 0, "b")
	waitForExpiry(6)
	requireCompact(t, db, defaultCompactionConfig)

	for _, instance := range dbs {
		result := nextWatchResult(t, watchDefaultKeys(t, instance, []string{"a", "expiring"}, WithWatchSnapshot(snapshot)))
		require.Len(t, result.Values, 2)
		require.Equal(t, changed, result.Values[0].Version)
		require.Equal(t, deletedKV("expiring", expiring), result.Values[1])
	}
	require.NoError(t, db.RemoveSnapshotFreeze(t.Context(), snapshot))
}

func TestWatchResume_FromNewSnapshotAfterListing(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	listed := setExpiringKeys(t, db, 0, "a", "b")

	snapshot, err := db.NewSnapshot(t.Context())
	require.NoError(t, err)

	changed := setExpiringKeys(t, db, 0, "b", "c")

	for kv, listErr := range db.ListKVs(t.Context(), "default", WithListKVSnapshot(*snapshot)) {
		require.NoError(t, listErr)
		require.Equal(t, listed, kv.Version)
	}

	watch := watchDefaultKeys(t, db, []string{"a", "b", "c"}, WithWatchSnapshot(*snapshot))
	values := nextWatchValues(t, watch)
	require.Len(t, values, 2)
	for _, kv := range values {
		require.Equal(t, changed, kv.Version)
	}

	next := setExpiringKeys(t, db, 0, "a")
	values = nextWatchValues(t, watch)
	require.Len(t, values, 1)
	require.Equal(t, next, values[0].Version)
}

func TestWatch_IdleGetsSnapshots(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1, WithTestOpenOptions(
		WithWatcher(WatcherConfig{PullInterval: 200 * time.Millisecond, SendTimeout: 5 * time.Second, IdleSnapshotInterval: 2 * time.Second}),
		withCustomSkipConfigValidation()))[0]

	watch := watchDefaultKeys(t, db, []string{"key"})
	keyspace, err := db.WatchKVs(t.Context(), types.WatchKeyspace("default"))
	require.NoError(t, err)

	// not a change of the key, but the snapshot is after it
	other := setExpiringKeys(t, db, 0, "other")
	require.Nil(t, nextWatchResult(t, keyspace).Snapshot)

	var result types.WatchResult
	for range 2 {
		result = nextWatchResult(t, watch)
		require.Empty(t, result.Values)
		require.GreaterOrEqual(t, result.Snapshot.Version(), other)
	}
	requireNoChange(t, keyspace, 0)

	version := setExpiringKeys(t, db, 0, "key")
	values := nextWatchValues(t, watchDefaultKeys(t, db, []string{"key"}, WithWatchSnapshot(*result.Snapshot)))
	require.Len(t, values, 1)
	require.Equal(t, version, values[0].Version)
}

func TestWatchResume_Invalid(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	snapshot, err := db.NewSnapshot(t.Context())
	require.NoError(t, err)
	filter, err := jqf.Parse("age >= 30")
	require.NoError(t, err)

	keys := types.WatchSpecificKeys(defaultKeys("key"))
	for name, tc := range map[string]struct {
		wf       types.WatchFilter
		opts     []WatchOption
		expected string
	}{
		"zero":            {keys, []WatchOption{WithWatchSnapshot(types.SnapshotRead{})}, "invalid snapshot"},
		"later version":   {keys, []WatchOption{WithWatchSnapshot(types.NewSnapshotRead(snapshot.Version()+1, snapshot.ServerTime()))}, "too far advanced"},
		"later time":      {keys, []WatchOption{WithWatchSnapshot(types.NewSnapshotRead(snapshot.Version(), snapshot.ServerTime().Add(time.Hour)))}, "in the future"},
		"include initial": {keys, []WatchOption{WithWatchSnapshot(*snapshot), WithWatchIncludeInitial()}, "cannot be combined"},
		"all":             {types.WatchAll(), []WatchOption{WithWatchSnapshot(*snapshot)}, "requires keys"},
		"keyspace":        {types.WatchKeyspace("default"), []WatchOption{WithWatchSnapshot(*snapshot)}, "requires keys"},
		"value":           {types.WatchValue(*filter), []WatchOption{WithWatchSnapshot(*snapshot)}, "requires keys"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := db.WatchKVs(t.Context(), tc.wf, tc.opts...)
			requireUserErr(t, err)
			require.ErrorContains(t, err, tc.expected)
			require.NotErrorIs(t, err, ErrSnapshotTooOld)
		})
	}
}
