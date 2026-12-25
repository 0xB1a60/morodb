package morodb

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func TestWatch(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 11)
	first := dbs[0]

	watchCtx, cancelFunc := context.WithCancel(t.Context())
	defer cancelFunc()

	watch, err := first.WatchKVs(watchCtx, types.WatchAll())
	require.NoError(t, err)

	var writeWG sync.WaitGroup

	keys := make([]string, 0)
	keysMu := sync.Mutex{}

	for i, db := range dbs {
		if i == 0 {
			continue
		}

		writeWG.Go(func() {
			key := uuid.NewString()
			keysMu.Lock()
			keys = append(keys, key)
			keysMu.Unlock()

			set, err := db.SetKVs(t.Context(), []types.KVSet{
				{
					Keyspace: "default",
					Key:      key,
					Value: toJson(t, map[string]any{
						"k1": uuid.NewString(),
					}),
				},
			})
			require.NoError(t, err)
			require.NotNil(t, set)
		})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	values := make([]types.WatchedKV, 0, 10)

top:
	for {
		select {
		case v, open := <-watch:
			if !open {
				break top
			}

			require.NoError(t, v.Err)
			values = append(values, v.Values...)
			if len(values) == 10 {
				cancelFunc()
			}
			require.LessOrEqual(t, len(values), 10)
		case <-ctx.Done():
			require.Fail(t, "timeout reached")
		}
	}

	slices.SortFunc(values, func(a, b types.WatchedKV) int {
		return cmp.Compare(a.Version, b.Version)
	})

	for i, value := range values {
		require.EqualValues(t, i+2, value.Version)
		require.True(t, slices.Contains(keys, value.Key))
	}
}

func TestWatch_Multi(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 11)
	firstDb := dbs[0]

	watchCtx, cancelFunc := context.WithCancel(t.Context())
	defer cancelFunc()

	firstWatch, err := firstDb.WatchKVs(watchCtx, types.WatchAll())
	require.NoError(t, err)

	secondWatch, err := firstDb.WatchKVs(watchCtx, types.WatchKeyspace("default"))
	require.NoError(t, err)

	thirdWatch, err := firstDb.WatchKVs(watchCtx, types.WatchSpecificKeys([]types.KVGet{
		{
			Keyspace: "default",
			Key:      "first",
		},
		{
			Keyspace: "default",
			Key:      "second",
		},
	}))
	require.NoError(t, err)

	forthWatch, err := firstDb.WatchKVs(watchCtx, types.WatchSpecificKeys([]types.KVGet{
		{
			Keyspace: "default",
			Key:      "first",
		},
	}))
	require.NoError(t, err)

	fifthWatch, err := firstDb.WatchKVs(watchCtx, types.WatchKeyspace("non-default"))
	require.NoError(t, err)

	valueFilter, err := jqf.Parse("k2 = 1")
	require.NoError(t, err)

	sixthWatch, err := firstDb.WatchKVs(watchCtx, types.WatchValue(*valueFilter))
	require.NoError(t, err)

	var writeWG sync.WaitGroup

	keys := make([]string, 0)
	keysMu := sync.Mutex{}

	for dbi, db := range dbs {
		writeWG.Go(func() {
			time.Sleep(time.Duration(rand.Intn(1000)) * time.Millisecond)

			for j := range 10 {
				val := map[string]any{
					"k1": uuid.NewString(),
				}

				var key string
				switch j {
				case 7:
					key = "first"
					if dbi != 7 {
						val["k2"] = 1
					}
				case 9:
					key = "second"
					val["k2"] = "2"
				default:
					key = uuid.NewString()
					keysMu.Lock()
					keys = append(keys, key)
					keysMu.Unlock()
				}

				set, err := db.SetKVs(t.Context(), []types.KVSet{
					{
						Keyspace: "default",
						Key:      key,
						Value:    toJson(t, val),
					},
				})
				require.NoError(t, err)
				require.NotNil(t, set)
			}
		})
	}

	var valueMu sync.RWMutex

	firstValues := make([]types.WatchedKV, 0, 10)
	secondValues := make([]types.WatchedKV, 0, 10)
	thirdValues := make([]types.WatchedKV, 0, 10)
	forthValues := make([]types.WatchedKV, 0, 10)
	fifthValues := make([]types.WatchedKV, 0, 10)
	sixthValues := make([]types.WatchedKV, 0, 10)

	go func() {
	top:
		for {
			select {
			case <-t.Context().Done():
				return
			case v, open := <-firstWatch:
				if !open {
					break top
				}
				if !assert.NoError(t, v.Err) {
					return
				}

				valueMu.Lock()
				firstValues = append(firstValues, v.Values...)
				valueMu.Unlock()
			case v, open := <-secondWatch:
				if !open {
					break top
				}
				if !assert.NoError(t, v.Err) {
					return
				}

				valueMu.Lock()
				secondValues = append(secondValues, v.Values...)
				valueMu.Unlock()
			case v, open := <-thirdWatch:
				if !open {
					break top
				}
				if !assert.NoError(t, v.Err) {
					return
				}

				valueMu.Lock()
				thirdValues = append(thirdValues, v.Values...)
				valueMu.Unlock()
			case v, open := <-forthWatch:
				if !open {
					break top
				}
				if !assert.NoError(t, v.Err) {
					return
				}

				valueMu.Lock()
				forthValues = append(forthValues, v.Values...)
				valueMu.Unlock()
			case v, open := <-fifthWatch:
				if !open {
					break top
				}
				if !assert.NoError(t, v.Err) {
					return
				}

				valueMu.Lock()
				fifthValues = append(fifthValues, v.Values...)
				valueMu.Unlock()
			case v, open := <-sixthWatch:
				if !open {
					break top
				}
				if !assert.NoError(t, v.Err) {
					return
				}

				valueMu.Lock()
				sixthValues = append(sixthValues, v.Values...)
				valueMu.Unlock()
			}
		}
	}()

	checkDone := func() bool {
		valueMu.RLock()
		defer valueMu.RUnlock()

		return len(firstValues) == 110 && len(secondValues) == 110 && len(thirdValues) == 22 && len(forthValues) == 11 && len(sixthValues) == 10
	}

	deadline := time.Now().Add(5 * eventTimeout)
	for time.Now().Before(deadline) && !checkDone() {
		time.Sleep(100 * time.Millisecond)
	}
	cancelFunc()

	require.Len(t, firstValues, 110)
	require.Len(t, secondValues, 110)
	require.Len(t, thirdValues, 22)
	require.Len(t, forthValues, 11)
	require.Empty(t, fifthValues)
	require.Len(t, sixthValues, 10)
}

func TestWatch_Many(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	g, gCtx := errgroup.WithContext(t.Context())
	for range 1_000_000 {
		g.Go(func() error {
			_, err := firstDb.WatchKVs(gCtx, types.WatchAll())
			return err
		})
	}
	require.NoError(t, g.Wait())
}

func TestWatch_Blocked(t *testing.T) {
	t.Parallel()

	// the lowest send timeout the config allows, so the blocked watch is closed sooner
	dbs := NewDatabases(t, 1, WithTestOpenOptions(WithWatcher(WatcherConfig{PullInterval: 5 * time.Second, SendTimeout: time.Second, IdleSnapshotInterval: 5 * time.Minute})))
	firstDb := dbs[0]

	watch, err := firstDb.WatchKVs(t.Context(), types.WatchAll())
	require.NoError(t, err)
	require.NotNil(t, watch)

	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      "first",
			Value: toJson(t, map[string]any{
				"k1": "v1",
			}),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, set)

	// not read for longer than the send timeout
	time.Sleep(chaosWait(3 * time.Second))

	require.Equal(t, types.WatchResult{Err: ErrCannotKeepUp}, <-watch)
	_, open := <-watch
	require.False(t, open)
}

func TestWatch_BlockedDoesNotAffectOthers(t *testing.T) {
	t.Parallel()

	// the lowest send timeout the config allows, so the blocked watch is closed sooner
	dbs := NewDatabases(t, 1, WithTestOpenOptions(WithWatcher(WatcherConfig{PullInterval: 5 * time.Second, SendTimeout: time.Second, IdleSnapshotInterval: 5 * time.Minute})))
	firstDb := dbs[0]

	// never read from
	blocked, err := firstDb.WatchKVs(t.Context(), types.WatchAll())
	require.NoError(t, err)

	healthy, err := firstDb.WatchKVs(t.Context(), types.WatchAll())
	require.NoError(t, err)

	// let both subscriptions be picked up
	time.Sleep(500 * time.Millisecond)

	for i, key := range []string{"first", "second", "third"} {
		// the blocked one is closed after the send timeout, while the second change waits to be sent to it
		if i == 2 {
			time.Sleep(3 * time.Second)

			require.Equal(t, types.WatchResult{Err: ErrCannotKeepUp}, <-blocked)
			_, open := <-blocked
			require.False(t, open)
		}

		_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"k": "v"})},
		})
		require.NoError(t, err)

		select {
		case change := <-healthy:
			require.NoError(t, change.Err)
			require.Len(t, change.Values, 1)
			require.Equal(t, key, change.Values[0].Key)
		case <-time.After(eventTimeout):
			require.FailNow(t, "healthy watcher did not receive the change", key)
		}
	}
}

func TestWatch_DoesNotReceiveChangesBeforeSubscription(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	firstCtx, cancelFirst := context.WithCancel(t.Context())
	defer cancelFirst()

	first, err := firstDb.WatchKVs(firstCtx, types.WatchAll())
	require.NoError(t, err)

	// let the subscription be picked up
	time.Sleep(500 * time.Millisecond)

	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "watched", Value: toJson(t, map[string]any{"k": "v"})},
	})
	require.NoError(t, err)

	change := <-first
	require.NoError(t, change.Err)
	require.Len(t, change.Values, 1)
	require.Equal(t, "watched", change.Values[0].Key)

	cancelFirst()
	_, open := <-first
	require.False(t, open)

	// nobody is watching
	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "unwatched", Value: toJson(t, map[string]any{"k": "v"})},
	})
	require.NoError(t, err)

	second, err := firstDb.WatchKVs(t.Context(), types.WatchAll())
	require.NoError(t, err)

	select {
	case change := <-second:
		require.NoError(t, change.Err)
		require.Empty(t, change.Values, "received a change from before the subscription")
	case <-time.After(2 * time.Second):
	}
}

func TestWatch_KeyspaceDeliversChangesOfSameKeyInVersionOrder(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	watcher, writer := dbs[0], dbs[1]

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	watch, err := watcher.WatchKVs(ctx, types.WatchKeyspace("default"))
	require.NoError(t, err)

	// let the subscription be picked up
	time.Sleep(500 * time.Millisecond)

	// written by another instance, so they are picked up together by the next pull
	// not waited for before reading, they can take longer than the send timeout
	g, gCtx := errgroup.WithContext(t.Context())
	g.Go(func() error {
		for i := range 3 {
			if _, err := writer.SetKVs(gCtx, []types.KVSet{
				{Keyspace: "default", Key: "key", Value: toJson(t, map[string]any{"i": i})},
			}); err != nil {
				return err
			}
		}
		return nil
	})

	values := make([]types.WatchedKV, 0, 3)
	for len(values) < 3 {
		select {
		case change, open := <-watch:
			require.True(t, open)
			require.NoError(t, change.Err)
			values = append(values, change.Values...)
		case <-time.After(eventTimeout):
			require.FailNow(t, "did not receive the changes")
		}
	}

	require.NoError(t, g.Wait())

	require.True(t, slices.IsSortedFunc(values, func(a, b types.WatchedKV) int {
		return cmp.Compare(a.Version, b.Version)
	}), "changes of the same key are not in version order: %v", lo.Map(values, func(item types.WatchedKV, _ int) uint64 {
		return item.Version
	}))
	require.EqualValues(t, 2, fromJson[map[string]any](t, values[len(values)-1].Value)["i"])
}

func TestWatch_StaleInstanceDoesNotReceiveChangesBeforeSubscription(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	watcher, writer := dbs[0], dbs[1]

	_, err := writer.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "before", Value: toJson(t, map[string]any{"k": "v"})},
	})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	watch, err := watcher.WatchKVs(ctx, types.WatchAll())
	require.NoError(t, err)

	// let the subscription be picked up
	time.Sleep(500 * time.Millisecond)

	_, err = writer.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "after", Value: toJson(t, map[string]any{"k": "v"})},
	})
	require.NoError(t, err)

	keys := make([]string, 0, 2)
	for !slices.Contains(keys, "after") {
		select {
		case change := <-watch:
			require.NoError(t, change.Err)
			for _, value := range change.Values {
				keys = append(keys, value.Key)
			}
		case <-time.After(eventTimeout):
			require.FailNow(t, "did not receive the change made after the subscription")
		}
	}

	require.Equal(t, []string{"after"}, keys, "received a change from before the subscription")
}

func TestWatch_ManyInstancesStartWatchingAtOnce(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 10)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	watches := make([]<-chan types.WatchResult, 0, len(dbs)-1)
	for _, db := range dbs[1:] {
		watch, err := db.WatchKVs(ctx, types.WatchAll())
		require.NoError(t, err)
		watches = append(watches, watch)
	}

	// let the subscriptions be picked up
	time.Sleep(500 * time.Millisecond)

	// every watcher registers itself in the locker after its first change, all at the same time
	_, err := dbs[0].SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "key", Value: toJson(t, map[string]any{"k": "v"})},
	})
	require.NoError(t, err)

	// read at the same time: the chaos mode delays each instance differently, and a change that is not taken
	// while waiting for a slower instance would reach the send timeout
	g, _ := errgroup.WithContext(t.Context())
	for _, watch := range watches {
		g.Go(func() error {
			select {
			case change, ok := <-watch:
				if !ok {
					return fmt.Errorf("the watch was closed")
				}
				return change.Err
			case <-time.After(eventTimeout):
				return fmt.Errorf("did not receive the change")
			}
		})
	}
	require.NoError(t, g.Wait())

	// the registrations reach the locker in the background, the chaos mode delays them
	requireLocker(t, dbs[0], func(t require.TestingT, l locker.Locker) {
		require.Len(t, l.Watchers, len(watches))
	})
}

func TestWatch_ValueFilterWithoutRawIsRejected(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.WatchKVs(t.Context(), types.WatchValue(jqf.Filter{Root: jqf.Group{Logic: "AND", Conditions: []jqf.Condition{
		{Path: []jqf.PathSegment{{Key: "status"}}, Operator: "=", Value: "a"},
	}}}))
	require.Error(t, err)

	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok, "expected a user error, got: %v", err)
	require.True(t, dbErr.IsUser())
}

func TestWatch_IncludeInitial(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "users", Key: "bob", Value: toJson(t, map[string]any{"name": "bob"})},
		{Keyspace: "orders", Key: "o1", Value: toJson(t, map[string]any{"name": "o1"})},
		{Keyspace: "users", Key: "alice", Value: toJson(t, map[string]any{"name": "alice"})},
		{Keyspace: "users", Key: "expired", Value: toJson(t, map[string]any{"name": "expired"}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(1))}},
	})
	require.NoError(t, err)

	// only the latest version of a key written more than once is sent
	latest, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "users", Key: "bob", Value: toJson(t, map[string]any{"name": "bob", "updated": true})},
	})
	require.NoError(t, err)

	time.Sleep(2 * time.Second)

	watch, err := firstDb.WatchKVs(t.Context(), types.WatchSpecificKeys([]types.KVGet{
		{Keyspace: "users", Key: "bob"},
		{Keyspace: "users", Key: "missing"},
		{Keyspace: "users", Key: "expired"},
		{Keyspace: "users", Key: "alice"},
		{Keyspace: "orders", Key: "o1"},
	}), WithWatchIncludeInitial())
	require.NoError(t, err)

	initial := <-watch
	require.NoError(t, initial.Err)
	require.GreaterOrEqual(t, initial.Snapshot.Version(), latest.Version)
	require.Equal(t, []types.KVGet{
		{Keyspace: "orders", Key: "o1"},
		{Keyspace: "users", Key: "alice"},
		{Keyspace: "users", Key: "bob"},
	}, lo.Map(initial.Values, func(kv types.WatchedKV, _ int) types.KVGet {
		return types.KVGet{Keyspace: kv.Keyspace, Key: kv.Key}
	}))
	for _, kv := range initial.Values[:2] {
		require.False(t, kv.IsDeleted)
		require.Equal(t, set.Version, kv.Version)
		require.JSONEq(t, string(toJson(t, map[string]any{"name": kv.Key})), string(kv.Value))
	}
	require.Equal(t, latest.Version, initial.Values[2].Version)
	require.JSONEq(t, `{"name":"bob","updated":true}`, string(initial.Values[2].Value))

	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "users", Key: "missing", Value: toJson(t, map[string]any{"name": "missing"})},
	})
	require.NoError(t, err)

	change := <-watch
	require.NoError(t, change.Err)
	require.Len(t, change.Values, 1)
	require.Equal(t, "missing", change.Values[0].Key)
	require.Greater(t, change.Values[0].Version, initial.Snapshot.Version())
}

func TestWatch_IncludeInitialOfMissingKeysAreEmpty(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	watch, err := firstDb.WatchKVs(t.Context(), types.WatchSpecificKeys([]types.KVGet{
		{Keyspace: "users", Key: "missing"},
	}), WithWatchIncludeInitial())
	require.NoError(t, err)

	initial := <-watch
	require.NoError(t, initial.Err)
	require.Empty(t, initial.Values)
}

func TestWatch_IncludeInitialDoNotRepeatOrMissChanges(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	watcher, writer := dbs[0], dbs[1]

	key := types.KVGet{Keyspace: "default", Key: "counter"}

	const writes = 20

	g, gCtx := errgroup.WithContext(t.Context())
	g.Go(func() error {
		for i := range writes {
			if _, err := writer.SetKVs(gCtx, []types.KVSet{
				{Keyspace: key.Keyspace, Key: key.Key, Value: toJson(t, map[string]any{"i": i})},
			}); err != nil {
				return err
			}
		}
		return nil
	})

	watch, err := watcher.WatchKVs(t.Context(), types.WatchSpecificKeys([]types.KVGet{key}), WithWatchIncludeInitial())
	require.NoError(t, err)

	// not after the writes, they can take longer than the send timeout
	initial := <-watch
	require.NoError(t, initial.Err)

	lastVersion := initial.Snapshot.Version()
	lastI := float64(-1)
	if len(initial.Values) != 0 {
		lastI = fromJson[map[string]float64](t, initial.Values[0].Value)["i"]
	}

	for lastI != writes-1 {
		select {
		case change, open := <-watch:
			require.True(t, open)
			require.NoError(t, change.Err)
			for _, kv := range change.Values {
				require.Greater(t, kv.Version, lastVersion, "a change was repeated")

				i := fromJson[map[string]float64](t, kv.Value)["i"]
				require.Equal(t, int(lastI)+1, int(i), "a change was missed")

				lastVersion = kv.Version
				lastI = i
			}
		case <-time.After(eventTimeout):
			require.FailNow(t, "did not receive the changes")
		}
	}
	require.NoError(t, g.Wait())
}

func TestWatch_IncludeInitialRequireKeys(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	filter, err := jqf.Parse("age >= 30")
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		wf  types.WatchFilter
		err string
	}{
		"all":      {types.WatchAll(), "initial values require keys"},
		"keyspace": {types.WatchKeyspace("users"), "initial values cannot be combined with the keyspace filter"},
		"value":    {types.WatchValue(*filter), "initial values cannot be combined with the value filter"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := firstDb.WatchKVs(t.Context(), tc.wf, WithWatchIncludeInitial())
			require.ErrorContains(t, err, tc.err)

			dbErr, ok := errors.AsType[*Error](err)
			require.True(t, ok, "expected a user error, got: %v", err)
			require.True(t, dbErr.IsUser())
		})
	}
}

// not parallel, the goroutines of the other tests would be counted
func TestWatch_DoesNotStartGoroutines(t *testing.T) {
	db := NewDatabases(t, 1)[0]
	set, err := db.SetKVs(t.Context(), []types.KVSet{{Keyspace: "default", Key: "key", Value: []byte(`{}`)}})
	require.NoError(t, err)
	require.NotNil(t, set)

	before := runtime.NumGoroutine()

	const count = 1_000
	g, _ := errgroup.WithContext(t.Context())
	for range count {
		g.Go(func() error {
			watch, err := db.WatchKVs(t.Context(), types.WatchSpecificKeys([]types.KVGet{{Keyspace: "default", Key: "key"}}), WithWatchIncludeInitial())
			if err != nil {
				return err
			}

			if initial := <-watch; len(initial.Values) != 1 {
				return fmt.Errorf("unexpected initial values: %+v", initial)
			}
			return nil
		})
	}
	require.NoError(t, g.Wait())
	require.Less(t, runtime.NumGoroutine()-before, count/10)
}

// not parallel, the goroutines of the other tests would be counted
func TestWatch_CloseWaitsForTheCanceledWatches(t *testing.T) {
	before := runtime.NumGoroutine()
	db := NewDatabases(t, 1, WithSkipClose())[0]

	count := 50_000
	if currentConfig.ChaosMode {
		// each watch is delayed on its own, 50 000 of them take over an hour
		count = 2_000
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for range count {
		_, err := db.WatchKVs(ctx, types.WatchAll())
		require.NoError(t, err)
	}

	cancel()
	require.NoError(t, db.Close(t.Context()))
	require.Less(t, runtime.NumGoroutine()-before, count/100)
}

func TestWatch_CanceledIsClosed(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]

	ctx, cancel := context.WithCancel(t.Context())
	canceled, err := db.WatchKVs(ctx, types.WatchKeyspace("default"))
	require.NoError(t, err)
	other, err := db.WatchKVs(t.Context(), types.WatchKeyspace("default"))
	require.NoError(t, err)
	cancel()

	afterCancel, err := db.WatchKVs(ctx, types.WatchKeyspace("default"))
	require.NoError(t, err)

	for _, watch := range []<-chan types.WatchResult{canceled, afterCancel} {
		select {
		case _, open := <-watch:
			require.False(t, open)
		case <-time.After(10 * time.Second):
			require.FailNow(t, "the watch was not closed")
		}
	}

	_, err = db.SetKVs(t.Context(), []types.KVSet{{Keyspace: "default", Key: "key", Value: []byte(`{}`)}})
	require.NoError(t, err)
	change, open := <-other
	require.True(t, open)
	require.Len(t, change.Values, 1)
}

func TestWatch_IsClosedWithTheDatabase(t *testing.T) {
	t.Parallel()

	// closing the database can take longer than the default send timeout in the chaos mode
	db := NewDatabases(t, 1, WithSkipClose(), WithTestOpenOptions(
		WithWatcher(WatcherConfig{PullInterval: 5 * time.Second, SendTimeout: eventTimeout, IdleSnapshotInterval: 5 * time.Minute})))[0]
	_, err := db.SetKVs(t.Context(), []types.KVSet{{Keyspace: "default", Key: "key", Value: []byte(`{}`)}})
	require.NoError(t, err)

	idle, err := db.WatchKVs(t.Context(), types.WatchAll())
	require.NoError(t, err)
	// its initial values are never taken
	pending, err := db.WatchKVs(t.Context(), types.WatchSpecificKeys([]types.KVGet{{Keyspace: "default", Key: "key"}}), WithWatchIncludeInitial())
	require.NoError(t, err)

	require.NoError(t, db.Close(t.Context()))
	for _, watch := range []<-chan types.WatchResult{idle, pending} {
		_, open := <-watch
		require.False(t, open)
	}
}

// a watch that goes on after the error would skip the changes that could not be read
func TestWatch_ClosedWhenChangesCannotBeRead(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]

	filter, err := jqf.Parse(`k = "v"`)
	require.NoError(t, err)

	filters := map[string]types.WatchFilter{
		"all":      types.WatchAll(),
		"keyspace": types.WatchKeyspace("default"),
		"value":    types.WatchValue(*filter),
		"keys":     types.WatchSpecificKeys([]types.KVGet{{Keyspace: "default", Key: "broken"}}),
	}

	version := setExpiringKeys(t, db, 0, "before")

	watches := make(map[string]<-chan types.WatchResult, len(filters))
	for name, wf := range filters {
		watch, watchErr := db.WatchKVs(t.Context(), wf)
		require.NoError(t, watchErr)
		watches[name] = watch
	}

	// a change with metadata that cannot be parsed, it is read together with the next set
	replayLog, err := sql.Open(extendedsqlite.ReplayLogDriver,
		extendedsqlite.ConnectionParameters(filepath.Join(db.Dir, "replay.log")).Replay().Build())
	require.NoError(t, err)
	_, err = replayLog.ExecContext(t.Context(),
		`INSERT INTO kvs (keyspace, key, value, is_deleted, version, metadata) VALUES ('default', 'broken', '{"k":"v"}', 0, ?, x'ff')`,
		version+1)
	require.NoError(t, err)
	require.NoError(t, replayLog.Close())

	require.Equal(t, version+1, setExpiringKeys(t, db, 0, "lost"))

	for name, watch := range watches {
		select {
		case change := <-watch:
			require.ErrorContains(t, change.Err, "unmarshaling metadata", name)
		case <-time.After(eventTimeout):
			require.FailNow(t, "did not receive the error", name)
		}
	}

	setExpiringKeys(t, db, 0, "after")

	for name, watch := range watches {
		select {
		case change, open := <-watch:
			require.False(t, open, "%s: went on after the error with %+v", name, change)
		case <-time.After(10 * time.Second):
			require.FailNow(t, "not closed after the error", name)
		}
	}

	// the changes after the ones that could not be read are still delivered to a new watch
	watch, err := db.WatchKVs(t.Context(), types.WatchAll())
	require.NoError(t, err)
	setExpiringKeys(t, db, 0, "again")
	values := nextWatchValues(t, watch)
	require.Len(t, values, 1)
	require.Equal(t, "again", values[0].Key)
}
