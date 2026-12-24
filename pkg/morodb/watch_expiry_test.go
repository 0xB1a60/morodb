package morodb

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/0xB1a60/morodb/internal/changewatcher"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// ttlSeconds returns the TTL to use in a test. In the chaos mode it is longer than the delays of the object storage,
// so a key does not expire before the test has done what it needs
func ttlSeconds(ttl uint64) uint64 {
	if currentConfig.ChaosMode {
		return ttl + 25
	}
	return ttl
}

// setExpiringKeys sets the keys of the default keyspace, ttl is in seconds, 0 when they do not expire
func setExpiringKeys(t *testing.T, db *DatabaseTestImpl, ttl uint64, keys ...string) uint64 {
	var expiresAt *expiremarker.ExpireMarker
	if ttl != 0 {
		expiresAt = &expiremarker.ExpireMarker{TTL: new(ttlSeconds(ttl))}
	}

	set, err := db.SetKVs(t.Context(), lo.Map(keys, func(key string, _ int) types.KVSet {
		return types.KVSet{Keyspace: "default", Key: key, Value: []byte(`{"k":"v"}`), ExpiresAt: expiresAt}
	}))
	require.NoError(t, err)
	return set.Version
}

func watchDefaultKeys(t *testing.T, db *DatabaseTestImpl, keys []string, opts ...WatchOption) <-chan types.WatchResult {
	watch, err := db.WatchKVs(t.Context(), types.WatchSpecificKeys(lo.Map(keys, func(key string, _ int) types.KVGet {
		return types.KVGet{Keyspace: "default", Key: key}
	})), opts...)
	require.NoError(t, err)
	return watch
}

func nextWatchValues(t *testing.T, watch <-chan types.WatchResult) []types.WatchedKV {
	select {
	case change, open := <-watch:
		require.True(t, open)
		require.NoError(t, change.Err)
		require.LessOrEqual(t, change.LowVersion, change.HighVersion)
		return change.Values
	case <-time.After(2 * time.Minute):
		require.FailNow(t, "did not receive a change")
		return nil
	}
}

func requireNoChange(t *testing.T, watch <-chan types.WatchResult, wait time.Duration) {
	select {
	case change := <-watch:
		require.FailNow(t, "received an unexpected change", "%+v", change)
	case <-time.After(wait):
	}
}

func deletedKV(key string, version uint64) types.WatchedKV {
	return types.WatchedKV{Keyspace: "default", Key: key, Version: version, IsDeleted: true}
}

func TestWatch_ExpiredKeyIsDeleted(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	watch := watchDefaultKeys(t, db, []string{"key"})

	version := setExpiringKeys(t, db, 2, "key")

	values := nextWatchValues(t, watch)
	require.Len(t, values, 1)
	require.False(t, values[0].IsDeleted)
	require.NotNil(t, values[0].ExpiresAt)

	require.Equal(t, []types.WatchedKV{deletedKV("key", version)}, nextWatchValues(t, watch))

	kvs, err := db.GetKVs(t.Context(), []types.KVGet{{Keyspace: "default", Key: "key"}})
	require.NoError(t, err)
	require.Empty(t, kvs)

	// deleted once
	requireNoChange(t, watch, 7*time.Second)
}

func TestWatch_ExistingKeyExpires(t *testing.T) {
	t.Parallel()

	for name, compact := range map[string]bool{"log": false, "block": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			db := NewDatabases(t, 1)[0]
			keys := []string{"key", "missing", "permanent"}
			setExpiringKeys(t, db, 0, "permanent")
			version := setExpiringKeys(t, db, 6, "key")
			if compact {
				requireCompact(t, db, types.CompactionConfig{MinSize: 1, BlockSize: defaultCompactionConfig.BlockSize})
			}

			watch := watchDefaultKeys(t, db, keys)
			withInitial := watchDefaultKeys(t, db, keys, WithWatchIncludeInitial())
			require.Len(t, nextWatchValues(t, withInitial), 2)

			expected := []types.WatchedKV{deletedKV("key", version)}
			require.Equal(t, expected, nextWatchValues(t, watch))
			require.Equal(t, expected, nextWatchValues(t, withInitial))
		})
	}
}

func TestWatch_KeyExpiredBeforeSubscribingIsNotSent(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	setExpiringKeys(t, db, 1, "key")
	time.Sleep(time.Duration(ttlSeconds(1)+2) * time.Second)

	requireNoChange(t, watchDefaultKeys(t, db, []string{"key"}), 7*time.Second)
}

func TestWatch_ChangedKeyDoesNotExpire(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(t *testing.T, db *DatabaseTestImpl) uint64{
		"extended":  func(t *testing.T, db *DatabaseTestImpl) uint64 { return setExpiringKeys(t, db, 3600, "key") },
		"permanent": func(t *testing.T, db *DatabaseTestImpl) uint64 { return setExpiringKeys(t, db, 0, "key") },
		"deleted": func(t *testing.T, db *DatabaseTestImpl) uint64 {
			set, err := db.SetKVs(t.Context(), []types.KVSet{{Keyspace: "default", Key: "key", IsDeleted: true}})
			require.NoError(t, err)
			return set.Version
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			db := NewDatabases(t, 1)[0]
			setExpiringKeys(t, db, 4, "key")
			watch := watchDefaultKeys(t, db, []string{"key"})

			version := change(t, db)
			values := nextWatchValues(t, watch)
			require.Len(t, values, 1)
			require.Equal(t, version, values[0].Version)

			requireNoChange(t, watch, 11*time.Second)
		})
	}
}

// the consumer knows the first value, so it must be told that the key is gone
func TestWatch_ChangeExpiredBeforeItWasReadIsDeleted(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	watcher, writer := dbs[0], dbs[1]

	watch := watchDefaultKeys(t, watcher, []string{"key"})
	setExpiringKeys(t, writer, 0, "key")
	require.Len(t, nextWatchValues(t, watch), 1)

	// the change was found by a poll that has just finished, so this one expires before the next poll
	version := setExpiringKeys(t, writer, 1, "key")

	values := nextWatchValues(t, watch)
	if !currentConfig.ChaosMode {
		require.Equal(t, []types.WatchedKV{deletedKV("key", version)}, values)
	}
	for !values[len(values)-1].IsDeleted {
		values = nextWatchValues(t, watch)
	}
	require.Equal(t, deletedKV("key", version), values[len(values)-1])
}

func TestWatch_KeysExpiredTogetherAreSentTogether(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	version := setExpiringKeys(t, db, 3, "a", "b", "c")

	both := watchDefaultKeys(t, db, []string{"a", "b"})
	same := watchDefaultKeys(t, db, []string{"b", "a"})
	single := watchDefaultKeys(t, db, []string{"b"})

	expected := []types.WatchedKV{deletedKV("a", version), deletedKV("b", version)}
	require.ElementsMatch(t, expected, nextWatchValues(t, both))
	require.ElementsMatch(t, expected, nextWatchValues(t, same))
	require.Equal(t, expected[1:], nextWatchValues(t, single))
}

func TestWatch_ExpiryIsOnlyForSpecificKeys(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]

	filter, err := jqf.Parse(`k = "v"`)
	require.NoError(t, err)

	watches := make([]<-chan types.WatchResult, 0, 3)
	for _, wf := range []types.WatchFilter{types.WatchAll(), types.WatchKeyspace("default"), types.WatchValue(*filter)} {
		watch, err := db.WatchKVs(t.Context(), wf)
		require.NoError(t, err)
		watches = append(watches, watch)
	}
	keys := watchDefaultKeys(t, db, []string{"key"})

	setExpiringKeys(t, db, 2, "key")
	for _, watch := range append(watches, keys) {
		require.Len(t, nextWatchValues(t, watch), 1)
	}

	require.True(t, nextWatchValues(t, keys)[0].IsDeleted)
	for _, watch := range watches {
		requireNoChange(t, watch, time.Second)
	}
}

// with this many keys the changed ones are found first, instead of seeking each of the watched ones
func TestWatch_ManyKeys(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]

	const perWatch = 10_240
	watches := make([]<-chan types.WatchResult, 0, 2)
	for i := range 2 {
		watches = append(watches, watchDefaultKeys(t, db, lo.Times(perWatch, func(j int) string {
			return strconv.Itoa(i*perWatch + j)
		})))
	}

	setExpiringKeys(t, db, 0, "not watched")
	version := setExpiringKeys(t, db, 3, "0", "1", strconv.Itoa(perWatch))

	require.Len(t, nextWatchValues(t, watches[0]), 2)
	require.Len(t, nextWatchValues(t, watches[1]), 1)
	require.ElementsMatch(t, []types.WatchedKV{deletedKV("0", version), deletedKV("1", version)}, nextWatchValues(t, watches[0]))
	require.Equal(t, []types.WatchedKV{deletedKV(strconv.Itoa(perWatch), version)}, nextWatchValues(t, watches[1]))
}

// a poll can read past the version of a watch before the watch is added
func TestWatch_AddedAfterItsVersionWasPolled(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	start := changewatcher.Start{Version: setExpiringKeys(t, db, 0, "key"), Time: time.Now()}

	// makes the polling go on past the start
	other := watchDefaultKeys(t, db, []string{"key"})
	version := setExpiringKeys(t, db, 4, "key")
	require.Len(t, nextWatchValues(t, other), 1)

	expiring := make(map[string]<-chan changewatcher.Change)
	for name, tc := range map[string]struct {
		wf      types.WatchFilter
		expires bool
	}{
		"same key":   {wf: types.WatchSpecificKeys([]types.KVGet{{Keyspace: "default", Key: "key"}}), expires: true},
		"other keys": {wf: types.WatchSpecificKeys([]types.KVGet{{Keyspace: "default", Key: "key"}, {Keyspace: "default", Key: "other"}}), expires: true},
		"keyspace":   {wf: types.WatchKeyspace("default")},
	} {
		changes, missed, closeFunc, err := db.changeWatcherClient.Add(t.Context(), tc.wf, start)
		require.NoError(t, err, name)
		defer closeFunc()

		require.NotNil(t, missed, name)
		require.Equal(t, start.Version, missed.LowVersion, name)
		require.Equal(t, version, missed.HighVersion, name)
		require.Len(t, missed.Values, 1, name)
		require.Equal(t, version, missed.Values[0].Version, name)

		if tc.expires {
			expiring[name] = changes
		}
	}

	for name, changes := range expiring {
		select {
		case change := <-changes:
			require.Equal(t, []types.WatchedKV{deletedKV("key", version)}, change.Values, name)
		case <-time.After(2 * time.Minute):
			require.FailNow(t, "did not expire", name)
		}
	}
}

func TestWatch_StartedDuringWritesDoNotRepeatOrMissChanges(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	key := types.KVGet{Keyspace: "default", Key: "counter"}

	const writes = 300

	g, ctx := errgroup.WithContext(t.Context())
	g.Go(func() error {
		for i := range writes {
			if _, err := db.SetKVs(ctx, []types.KVSet{{
				Keyspace: key.Keyspace, Key: key.Key, Value: []byte(`{"i":` + strconv.Itoa(i) + `}`),
			}}); err != nil {
				return err
			}
		}
		return nil
	})

	for range 100 {
		watchCtx, cancel := context.WithCancel(t.Context())
		watch, err := db.WatchKVs(watchCtx, types.WatchSpecificKeys([]types.KVGet{key}), WithWatchIncludeInitial())
		require.NoError(t, err)

		last := -1
		initial := nextWatchValues(t, watch)
		if len(initial) != 0 {
			last = fromJson[map[string]int](t, initial[0].Value)["i"]
		}

		if last != writes-1 {
			for _, kv := range nextWatchValues(t, watch) {
				i := fromJson[map[string]int](t, kv.Value)["i"]
				require.Equal(t, last+1, i, "a change was missed or repeated")
				last = i
			}
		}
		cancel()
	}
	require.NoError(t, g.Wait())
}
