package morodb

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func requireTransact(t testing.TB, db Database, checks []types.KVCheck, writes ...types.KVWrite) uint64 {
	t.Helper()
	res, err := db.TransactKVs(t.Context(), checks, writes, nil)
	require.NoError(t, err)
	return res.Version
}

// requireMissing checks that none of the keys exist
func requireMissing(t testing.TB, db Database, keys ...types.KVGet) {
	t.Helper()
	found, err := db.ExistKVs(t.Context(), keys)
	require.NoError(t, err)
	require.Empty(t, found)
}

func requireValue(t testing.TB, db Database, key types.KVGet, version uint64, value string) {
	t.Helper()
	kvs, err := db.GetKVs(t.Context(), []types.KVGet{key})
	require.NoError(t, err)
	require.Len(t, kvs, 1)
	require.Equal(t, version, kvs[0].Version)
	require.Equal(t, value, string(kvs[0].Value))
}

// every kind of check, for a key in each state, with the state both in the log and in the blocks
func TestTransact_Checks(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	firstDb, secondDb := dbs[0], dbs[1]

	expired := types.KVSet{Keyspace: "checked", Key: "expired", Value: types.JSON(`{"n":1}`), ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(1))}}
	created, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "checked", Key: "existing", Value: types.JSON(`{"n":1}`)},
		{Keyspace: "checked", Key: "deleted", Value: types.JSON(`{"n":1}`)},
		expired,
		// to have enough to compact
		{Keyspace: "other", Key: "key", Value: toJson(t, map[string]any{"pad": strings.Repeat("x", 200)})},
	})
	require.NoError(t, err)
	requireSet(t, firstDb, []types.KVSet{{Keyspace: "checked", Key: "deleted", IsDeleted: true}})
	waitExpired(t, firstDb, expired)

	const missingReason = "does not exist"
	for _, state := range []string{"log", "blocks"} {
		if state == "blocks" {
			requireCompact(t, firstDb, defaultCompactionConfig)
		}

		for _, tc := range []struct {
			name  string
			check types.KVCheck
			// existing and missing are part of the reason of the failure, empty when the check holds
			existing string
			missing  string
		}{
			{"must exist", types.KVCheck{MustExist: true}, "", missingReason},
			{"new", types.KVCheck{ExpectedVersion: new(uint64(0))}, "already exists", ""},
			{"version", types.KVCheck{ExpectedVersion: &created.Version}, "", missingReason},
			{"other version", types.KVCheck{ExpectedVersion: new(created.Version + 100)}, "differs from the current version", missingReason},
			{"precondition", types.KVCheck{ExpectedPrecondition: mustFilter(t, "n = 1")}, "", missingReason},
			{"other precondition", types.KVCheck{ExpectedPrecondition: mustFilter(t, "n = 2")}, "does not match", missingReason},
			{"not present", types.KVCheck{ExpectedPrecondition: mustFilter(t, "other not present")}, "", missingReason},
		} {
			for _, key := range []string{"existing", "missing", "deleted", "expired"} {
				t.Run(fmt.Sprintf("%s/%s/%s", state, tc.name, key), func(t *testing.T) {
					reason, currentVersion := tc.missing, uint64(0)
					if key == "existing" {
						reason, currentVersion = tc.existing, created.Version
					}

					check := tc.check
					check.Keyspace, check.Key = "checked", key
					written := types.KVGet{Keyspace: "written", Key: t.Name()}

					res, err := secondDb.TransactKVs(t.Context(), []types.KVCheck{check}, []types.KVWrite{
						{Keyspace: written.Keyspace, Key: written.Key, Value: types.JSON(`{"n":9}`)},
					}, nil)
					if reason == "" {
						require.NoError(t, err)
						requireValue(t, firstDb, written, res.Version, `{"n":9}`)
						return
					}

					failures := requirePreconditionFailed(t, err)
					require.Len(t, failures, 1)
					require.Equal(t, "checked", failures[0].Keyspace)
					require.Equal(t, key, failures[0].Key)
					require.Equal(t, currentVersion, failures[0].CurrentVersion)
					require.Contains(t, failures[0].Reason, reason)
					requireMissing(t, firstDb, written)
				})
			}
		}
	}
}

func TestTransact_WritesAreAtomic(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	a, b, c := types.KVGet{Keyspace: "first", Key: "a"}, types.KVGet{Keyspace: "second", Key: "b"}, types.KVGet{Keyspace: "second", Key: "c"}
	requireSet(t, db, []types.KVSet{
		{Keyspace: a.Keyspace, Key: a.Key, Value: types.JSON(`{"n":1}`)},
		{Keyspace: b.Keyspace, Key: b.Key, Value: types.JSON(`{"n":1}`)},
	})

	version := requireTransact(t, db,
		[]types.KVCheck{{Keyspace: a.Keyspace, Key: a.Key, MustExist: true}},
		types.KVWrite{Keyspace: a.Keyspace, Key: a.Key, Value: types.JSON(`{"n":2}`)},
		types.KVWrite{Keyspace: b.Keyspace, Key: b.Key, IsDeleted: true},
		types.KVWrite{Keyspace: c.Keyspace, Key: c.Key, Value: types.JSON(`{"n":3}`), ExpiresAt: benchmarkDay},
	)
	requireValue(t, db, a, version, `{"n":2}`)
	requireMissing(t, db, b)
	requireValue(t, db, c, version, `{"n":3}`)

	found, err := db.ExistKVs(t.Context(), []types.KVGet{c})
	require.NoError(t, err)
	require.NotNil(t, found[0].ExpiresAt)
}

func TestTransact_ReportsEveryFailure(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	created, err := db.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "a", Value: types.JSON(`{"n":1}`)},
		{Keyspace: "default", Key: "b", Value: types.JSON(`{"n":2}`)},
	})
	require.NoError(t, err)

	_, err = db.TransactKVs(t.Context(), []types.KVCheck{
		{Keyspace: "default", Key: "missing", MustExist: true},
		{Keyspace: "default", Key: "a", MustExist: true},
		{Keyspace: "default", Key: "b", ExpectedPrecondition: mustFilter(t, "n = 1")},
		{Keyspace: "other", Key: "a", ExpectedVersion: new(uint64(7))},
	}, []types.KVWrite{
		{Keyspace: "default", Key: "a", Value: types.JSON(`{"n":9}`)},
		{Keyspace: "default", Key: "new", Value: types.JSON(`{"n":9}`)},
	}, nil)
	require.Equal(t, []PreconditionFailure{
		{Keyspace: "default", Key: "missing", Reason: "expected an existing key, but the key does not exist"},
		{Keyspace: "default", Key: "b", CurrentVersion: created.Version,
			Reason: fmt.Sprintf("the value at version %d does not match the expected precondition", created.Version)},
		{Keyspace: "other", Key: "a", Reason: "expected version 7, but the key does not exist"},
	}, requirePreconditionFailed(t, err))
	require.True(t, strings.HasPrefix(err.Error(), "precondition failed for default/missing: "), err)

	requireValue(t, db, types.KVGet{Keyspace: "default", Key: "a"}, created.Version, `{"n":1}`)
	requireMissing(t, db, types.KVGet{Keyspace: "default", Key: "new"})
}

func TestTransact_CheckedKeyIsWritten(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	key := types.KVGet{Keyspace: "default", Key: "key"}
	exists := []types.KVCheck{{Keyspace: key.Keyspace, Key: key.Key, MustExist: true}}
	isNew := []types.KVCheck{{Keyspace: key.Keyspace, Key: key.Key, ExpectedVersion: new(uint64(0))}}
	write := func(value string) types.KVWrite {
		return types.KVWrite{Keyspace: key.Keyspace, Key: key.Key, Value: types.JSON(value)}
	}

	// update, but never create
	_, err := db.TransactKVs(t.Context(), exists, []types.KVWrite{write(`{"n":1}`)}, nil)
	requirePreconditionFailed(t, err)
	requireMissing(t, db, key)

	// create, but never update
	created := requireTransact(t, db, isNew, write(`{"n":1}`))
	_, err = db.TransactKVs(t.Context(), isNew, []types.KVWrite{write(`{"n":2}`)}, nil)
	requirePreconditionFailed(t, err)
	requireValue(t, db, key, created, `{"n":1}`)

	updated := requireTransact(t, db, exists, write(`{"n":2}`))
	requireValue(t, db, key, updated, `{"n":2}`)

	requireTransact(t, db, exists, types.KVWrite{Keyspace: key.Keyspace, Key: key.Key, IsDeleted: true})
	requireMissing(t, db, key)
}

func TestTransact_Invalid(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	isNew := []types.KVCheck{{Keyspace: "default", Key: "a", ExpectedVersion: new(uint64(0))}}
	write := types.KVWrite{Keyspace: "default", Key: "a", Value: types.JSON(`{}`)}

	for _, tc := range []struct {
		name     string
		checks   []types.KVCheck
		writes   []types.KVWrite
		expected string
	}{
		{"no checks", nil, []types.KVWrite{write}, "at least one check"},
		{"no writes", isNew, nil, "at least one write"},
		{"both empty", nil, nil, "at least one check"},
		{"no condition", []types.KVCheck{{Keyspace: "default", Key: "a"}}, []types.KVWrite{write}, "exactly one of"},

		// same rules as in a set
		{"duplicate write", isNew, []types.KVWrite{write, write}, "duplicate key"},
		{"invalid value", isNew, []types.KVWrite{{Keyspace: "default", Key: "a", Value: types.JSON(`[]`)}}, "invalid value"},
		{"no value", isNew, []types.KVWrite{{Keyspace: "default", Key: "a"}}, "invalid value"},
		{"zero ttl", isNew, []types.KVWrite{{Keyspace: "default", Key: "a", Value: types.JSON(`{}`), ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(0))}}}, "ttl must be bigger than 0"},
		{"delete with value", isNew, []types.KVWrite{write, {Keyspace: "default", Key: "b", Value: types.JSON(`{}`), IsDeleted: true}}, "value must not be set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.TransactKVs(t.Context(), tc.checks, tc.writes, nil)
			require.ErrorContains(t, err, tc.expected)
			require.True(t, isUserErr(err), err)
		})
	}
	requireMissing(t, db, types.KVGet{Keyspace: "default", Key: "a"}, types.KVGet{Keyspace: "default", Key: "b"})
}

// a key that is only checked keeps its version and expiry, and its watches receive nothing
func TestTransact_CheckedKeyIsNotChanged(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	checked, written := types.KVGet{Keyspace: "default", Key: "checked"}, types.KVGet{Keyspace: "default", Key: "written"}
	requireSet(t, db, []types.KVSet{{Keyspace: checked.Keyspace, Key: checked.Key, Value: types.JSON(`{"n":1}`), ExpiresAt: benchmarkDay}})
	before, err := db.GetKVs(t.Context(), []types.KVGet{checked})
	require.NoError(t, err)
	require.NotNil(t, before[0].ExpiresAt)

	watch, err := db.WatchKVs(t.Context(), types.WatchSpecificKeys([]types.KVGet{checked, written}))
	require.NoError(t, err)

	version := requireTransact(t, db,
		[]types.KVCheck{{Keyspace: checked.Keyspace, Key: checked.Key, ExpectedPrecondition: mustFilter(t, "n = 1")}},
		types.KVWrite{Keyspace: written.Keyspace, Key: written.Key, Value: types.JSON(`{"n":2}`)},
	)

	// both keys would be in the same change
	for {
		change := <-watch
		require.NoError(t, change.Err)
		if len(change.Values) == 0 {
			continue
		}
		require.Len(t, change.Values, 1)
		require.Equal(t, written.Key, change.Values[0].Key)
		require.Equal(t, version, change.Values[0].Version)
		break
	}

	after, err := db.GetKVs(t.Context(), []types.KVGet{checked})
	require.NoError(t, err)
	require.Equal(t, before, after)
}

// another instance keeps changing the checked key, which must not fail a check that only needs it to exist
func TestTransact_MustExistWhileTheKeyChanges(t *testing.T) {
	t.Parallel()

	const writes = 30

	dbs := NewDatabases(t, 2)
	change := func(n int) {
		_, err := dbs[0].SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: "checked", Value: toJson(t, map[string]any{"n": n})},
		})
		assert.NoError(t, err)
	}
	change(0)

	var wg sync.WaitGroup
	wg.Go(func() {
		for n := range writes {
			change(n + 1)
		}
	})
	wg.Go(func() {
		for n := range writes {
			_, err := dbs[1].TransactKVs(t.Context(),
				[]types.KVCheck{{Keyspace: "default", Key: "checked", MustExist: true}},
				[]types.KVWrite{{Keyspace: "written", Key: strconv.Itoa(n), Value: types.JSON(`{}`)}}, nil)
			assert.NoError(t, err)
		}
	})
	wg.Wait()
}

// two transactions check the key that the other one writes, only one of them may succeed
func TestTransact_WriteSkew(t *testing.T) {
	t.Parallel()

	const rounds = 20

	dbs := NewDatabases(t, 2)
	for round := range rounds {
		keyspace := "round" + strconv.Itoa(round)

		var wg sync.WaitGroup
		var succeeded atomic.Uint64
		for i, db := range dbs {
			own, other := strconv.Itoa(i), strconv.Itoa(1-i)
			wg.Go(func() {
				_, err := db.TransactKVs(t.Context(),
					[]types.KVCheck{{Keyspace: keyspace, Key: other, ExpectedVersion: new(uint64(0))}},
					[]types.KVWrite{{Keyspace: keyspace, Key: own, Value: types.JSON(`{}`)}}, nil)
				if err == nil {
					succeeded.Add(1)
					return
				}
				dbErr, ok := errors.AsType[*Error](err)
				assert.True(t, ok && dbErr.IsPreconditionFailed(), "unexpected error: %v", err)
			})
		}
		wg.Wait()
		require.EqualValues(t, 1, succeeded.Load())
	}
}

func TestTransact_ConcurrentCreate(t *testing.T) {
	t.Parallel()

	const workersPerDb = 5

	dbs := NewDatabases(t, 3)
	key := types.KVGet{Keyspace: "default", Key: "key"}

	var wg sync.WaitGroup
	var created atomic.Uint64
	var version atomic.Uint64
	for _, db := range dbs {
		for range workersPerDb {
			wg.Go(func() {
				res, err := db.TransactKVs(t.Context(),
					[]types.KVCheck{{Keyspace: key.Keyspace, Key: key.Key, ExpectedVersion: new(uint64(0))}},
					[]types.KVWrite{{Keyspace: key.Keyspace, Key: key.Key, Value: types.JSON(`{}`)}}, nil)
				if err == nil {
					created.Add(1)
					version.Store(res.Version)
					return
				}
				dbErr, ok := errors.AsType[*Error](err)
				assert.True(t, ok && dbErr.IsPreconditionFailed(), "unexpected error: %v", err)
			})
		}
	}
	wg.Wait()

	require.EqualValues(t, 1, created.Load())
	requireValue(t, dbs[0], key, version.Load(), `{}`)
}

// one instance keeps switching the checked key, while the others write only while it is on. As all writes have one
// order of versions, no write may be stored while the key is off
func TestTransact_NeverBasedOnOutdatedValue(t *testing.T) {
	t.Parallel()

	const switches, writes = 30, 15

	dbs := NewDatabases(t, 3)
	isOn := mustFilter(t, "on = true")

	set := func(on bool) uint64 {
		res, err := dbs[0].SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: "switch", Value: toJson(t, map[string]any{"on": on})},
		})
		require.NoError(t, err)
		return res.Version
	}

	type change struct {
		version uint64
		on      bool
	}
	changes := []change{{version: set(true), on: true}}

	var mu sync.Mutex
	var stored []uint64

	var wg sync.WaitGroup
	for i, db := range dbs[1:] {
		wg.Go(func() {
			for n := range writes {
				res, err := db.TransactKVs(t.Context(),
					[]types.KVCheck{{Keyspace: "default", Key: "switch", ExpectedPrecondition: isOn}},
					[]types.KVWrite{{Keyspace: "written", Key: fmt.Sprintf("%d-%d", i, n), Value: types.JSON(`{}`)}}, nil)
				if err != nil {
					dbErr, ok := errors.AsType[*Error](err)
					assert.True(t, ok && dbErr.IsPreconditionFailed(), "unexpected error: %v", err)
					continue
				}
				mu.Lock()
				stored = append(stored, res.Version)
				mu.Unlock()
			}
		})
	}
	for i := range switches {
		on := i%2 != 0
		changes = append(changes, change{version: set(on), on: on})
	}
	wg.Wait()

	for _, version := range stored {
		var current change
		for _, c := range changes {
			if c.version < version {
				current = c
			}
		}
		require.True(t, current.on, "version %d was written while the key was off since version %d", version, current.version)
	}
}

func TestTransact_Lease(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	leaseKey, result := types.KVGet{Keyspace: "leases", Key: "job1"}, types.KVGet{Keyspace: "results", Key: "job1"}

	take := func(db Database, owner string, ttl uint64) (*TransactResult, error) {
		return db.TransactKVs(t.Context(),
			[]types.KVCheck{{Keyspace: leaseKey.Keyspace, Key: leaseKey.Key, ExpectedVersion: new(uint64(0))}},
			[]types.KVWrite{{
				Keyspace: leaseKey.Keyspace, Key: leaseKey.Key, Value: toJson(t, map[string]any{"owner": owner}),
				ExpiresAt: &expiremarker.ExpireMarker{TTL: &ttl},
			}}, nil)
	}
	save := func(db Database, lease uint64, value string) (*TransactResult, error) {
		return db.TransactKVs(t.Context(),
			[]types.KVCheck{{Keyspace: leaseKey.Keyspace, Key: leaseKey.Key, ExpectedVersion: &lease}},
			[]types.KVWrite{{Keyspace: result.Keyspace, Key: result.Key, Value: types.JSON(value)}}, nil)
	}

	ttl := ttlSeconds(3)
	first, err := take(dbs[0], "first", ttl)
	require.NoError(t, err)
	_, err = take(dbs[1], "second", ttl)
	requirePreconditionFailed(t, err)

	saved, err := save(dbs[0], first.Version, `{"by":"first"}`)
	require.NoError(t, err)

	var second *TransactResult
	require.Eventually(t, func() bool {
		second, err = take(dbs[1], "second", 24*60*60)
		return err == nil
	}, time.Duration(ttl)*time.Second+eventTimeout, 100*time.Millisecond)

	// the first worker does not know that it has lost the lease
	_, err = save(dbs[0], first.Version, `{"by":"late"}`)
	failures := requirePreconditionFailed(t, err)
	require.Equal(t, second.Version, failures[0].CurrentVersion)
	requireValue(t, dbs[1], result, saved.Version, `{"by":"first"}`)

	saved, err = save(dbs[1], second.Version, `{"by":"second"}`)
	require.NoError(t, err)
	requireValue(t, dbs[0], result, saved.Version, `{"by":"second"}`)
}
