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
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func mustFilter(t testing.TB, expr string) *jqf.Filter {
	t.Helper()
	filter, err := jqf.Parse(expr)
	require.NoError(t, err)
	return filter
}

func requirePreconditionFailed(t testing.TB, err error) []PreconditionFailure {
	t.Helper()

	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok, "expected a precondition error, got: %v", err)
	require.True(t, dbErr.IsPreconditionFailed(), err)
	require.False(t, dbErr.IsUser())

	preconditionErr, ok := errors.AsType[*PreconditionError](err)
	require.True(t, ok)
	require.NotEmpty(t, preconditionErr.Failures)
	return preconditionErr.Failures
}

func TestSet_ExpectedPrecondition(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	firstDb, secondDb := dbs[0], dbs[1]
	key := types.KVGet{Keyspace: "jobs", Key: "a"}

	set := func(value string, precondition string) (*SetResult, error) {
		return secondDb.SetKVs(t.Context(), []types.KVSet{{
			Keyspace: key.Keyspace, Key: key.Key, Value: types.JSON(value), IsDeleted: value == "",
			ExpectedPrecondition: mustFilter(t, precondition),
		}})
	}
	requireStored := func(value string, version uint64) {
		t.Helper()
		kvs, err := firstDb.GetKVs(t.Context(), []types.KVGet{key})
		require.NoError(t, err)
		require.Len(t, kvs, 1)
		require.Equal(t, value, string(kvs[0].Value))
		require.Equal(t, version, kvs[0].Version)
	}

	// a key that does not exist never matches
	for _, precondition := range []string{`status = "pending"`, `status not present`} {
		_, err := set(`{"status":"running"}`, precondition)
		failures := requirePreconditionFailed(t, err)
		require.Len(t, failures, 1)
		require.Zero(t, failures[0].CurrentVersion)
		require.Contains(t, failures[0].Reason, "does not exist")
	}

	created, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: key.Keyspace, Key: key.Key, Value: types.JSON(`{"status":"pending"}`)},
	})
	require.NoError(t, err)

	_, err = set(`{"status":"done"}`, `status = "running"`)
	failures := requirePreconditionFailed(t, err)
	require.Equal(t, "jobs", failures[0].Keyspace)
	require.Equal(t, "a", failures[0].Key)
	require.Equal(t, created.Version, failures[0].CurrentVersion)
	require.Contains(t, failures[0].Reason, "does not match")
	requireStored(`{"status":"pending"}`, created.Version)

	// from the log
	running, err := set(`{"status":"running"}`, `status = "pending"`)
	require.NoError(t, err)
	requireStored(`{"status":"running"}`, running.Version)

	// from the blocks, the other key is there to have enough to compact
	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "other", Key: "key", Value: toJson(t, map[string]any{"pad": strings.Repeat("x", 200)})},
	})
	require.NoError(t, err)
	requireCompact(t, firstDb, defaultCompactionConfig)
	_, err = set(`{"status":"done"}`, `status = "pending"`)
	requirePreconditionFailed(t, err)

	done, err := set(`{"status":"done"}`, `status = "running"`)
	require.NoError(t, err)
	requireStored(`{"status":"done"}`, done.Version)

	// delete
	_, err = set("", `status = "running"`)
	requirePreconditionFailed(t, err)
	_, err = set("", `status = "done"`)
	require.NoError(t, err)

	// a deleted key no longer matches
	_, err = set(`{"status":"done"}`, `status = "done"`)
	requirePreconditionFailed(t, err)
}

func TestSet_ExpectedPrecondition_Expired(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	set := func(expiresAt *expiremarker.ExpireMarker, precondition *jqf.Filter) error {
		_, err := db.SetKVs(t.Context(), []types.KVSet{{
			Keyspace: "default", Key: "key", Value: types.JSON(`{"n":1}`), ExpiresAt: expiresAt, ExpectedPrecondition: precondition,
		}})
		return err
	}

	require.NoError(t, set(&expiremarker.ExpireMarker{TTL: new(uint64(2))}, nil))
	require.Eventually(t, func() bool {
		// a write moves the time of the object storage forward
		_, err := db.SetKVs(t.Context(), []types.KVSet{{Keyspace: "default", Key: "other", Value: types.JSON(`{}`)}})
		assert.NoError(t, err)
		kvs, err := db.ExistKVs(t.Context(), []types.KVGet{{Keyspace: "default", Key: "key"}})
		return assert.NoError(t, err) && len(kvs) == 0
	}, 30*time.Second, 200*time.Millisecond)

	failures := requirePreconditionFailed(t, set(nil, mustFilter(t, "n = 1")))
	require.Zero(t, failures[0].CurrentVersion)
}

// a single key that does not match rejects the whole set, and all of them are reported
func TestSet_ExpectedPrecondition_Atomic(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	created, err := db.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "a", Value: types.JSON(`{"n":1}`)},
		{Keyspace: "default", Key: "b", Value: types.JSON(`{"n":2}`)},
	})
	require.NoError(t, err)

	value := types.JSON(`{"n":9}`)
	_, err = db.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "missing", Value: value, ExpectedVersion: new(uint64(5))},
		{Keyspace: "default", Key: "unconditional", Value: value},
		{Keyspace: "default", Key: "a", Value: value, ExpectedPrecondition: mustFilter(t, "n = 1")},
		{Keyspace: "default", Key: "b", Value: value, ExpectedPrecondition: mustFilter(t, "n = 1")},
	})
	failures := requirePreconditionFailed(t, err)
	require.Len(t, failures, 2)
	require.Equal(t, "missing", failures[0].Key)
	require.Zero(t, failures[0].CurrentVersion)
	require.Equal(t, "b", failures[1].Key)
	require.Equal(t, created.Version, failures[1].CurrentVersion)

	kvs, err := db.ExistKVs(t.Context(), []types.KVGet{
		{Keyspace: "default", Key: "a"}, {Keyspace: "default", Key: "b"},
		{Keyspace: "default", Key: "missing"}, {Keyspace: "default", Key: "unconditional"},
	})
	require.NoError(t, err)
	require.Len(t, kvs, 2)
	for _, kv := range kvs {
		require.Equal(t, created.Version, kv.Version)
	}
}

// many workers of different instances claim the same jobs, each job must be claimed exactly once
func TestSet_ExpectedPrecondition_ConcurrentClaim(t *testing.T) {
	t.Parallel()

	const jobs, workersPerDb = 5, 4

	dbs := NewDatabases(t, 3)
	for job := range jobs {
		_, err := dbs[0].SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "jobs", Key: strconv.Itoa(job), Value: types.JSON(`{"status":"pending"}`)},
		})
		require.NoError(t, err)
	}
	pending := mustFilter(t, `status = "pending"`)

	var claims [jobs]atomic.Uint64
	var owners [jobs]atomic.Pointer[string]

	var wg sync.WaitGroup
	for i, db := range dbs {
		for worker := range workersPerDb {
			owner := fmt.Sprintf("%d-%d", i, worker)
			wg.Go(func() {
				for job := range jobs {
					_, err := db.SetKVs(t.Context(), []types.KVSet{{
						Keyspace: "jobs", Key: strconv.Itoa(job),
						Value:                types.JSON(fmt.Sprintf(`{"status":"running","owner":%q}`, owner)),
						ExpectedPrecondition: pending,
					}})
					if err == nil {
						claims[job].Add(1)
						owners[job].Store(&owner)
						continue
					}
					dbErr, ok := errors.AsType[*Error](err)
					assert.True(t, ok && dbErr.IsPreconditionFailed(), "unexpected error: %v", err)
				}
			})
		}
	}
	wg.Wait()

	for job := range jobs {
		require.EqualValues(t, 1, claims[job].Load(), "claims of job %d", job)

		kvs, err := dbs[0].GetKVs(t.Context(), []types.KVGet{{Keyspace: "jobs", Key: strconv.Itoa(job)}})
		require.NoError(t, err)
		require.Equal(t, *owners[job].Load(), fromJson[map[string]string](t, kvs[0].Value)["owner"])
	}
}

func TestSet_ExpectedPrecondition_Invalid(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	value := types.JSON(`{}`)
	filter := mustFilter(t, "n = 1")

	tooMany := make([]types.KVSet, 0, 10_241)
	for i := range 10_241 {
		set := types.KVSet{Keyspace: "default", Key: strconv.Itoa(i), Value: value, ExpectedPrecondition: filter}
		if i%2 == 0 {
			set.ExpectedVersion, set.ExpectedPrecondition = new(uint64(1)), nil
		}
		tooMany = append(tooMany, set)
	}

	for _, tc := range []struct {
		name     string
		values   []types.KVSet
		opts     []SetOption
		expected string
	}{
		{"batch", []types.KVSet{{Keyspace: "default", Key: "a", Value: value, ExpectedPrecondition: filter}}, []SetOption{WithSetBatch()}, "batch does not support"},
		{"empty", []types.KVSet{{Keyspace: "default", Key: "a", Value: value, ExpectedPrecondition: &jqf.Filter{}}}, nil, "must not be empty"},
		{"with version", []types.KVSet{{Keyspace: "default", Key: "a", Value: value, ExpectedPrecondition: filter, ExpectedVersion: new(uint64(1))}}, nil, "not both"},
		{"with version 0", []types.KVSet{{Keyspace: "default", Key: "a", Value: value, ExpectedPrecondition: filter, ExpectedVersion: new(uint64(0))}}, nil, "not both"},
		{"too many", tooMany, nil, "specify at most 10240 keys"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.SetKVs(t.Context(), tc.values, tc.opts...)
			require.ErrorContains(t, err, tc.expected)
			require.True(t, isUserErr(err), err)
		})
	}
}

// both kinds can be in the same set, on different keys
func TestSet_ExpectedPrecondition_MixedWithExpectedVersion(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	created, err := db.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "a", Value: types.JSON(`{"n":1}`)},
		{Keyspace: "default", Key: "b", Value: types.JSON(`{"n":2}`)},
	})
	require.NoError(t, err)

	values := []types.KVSet{
		{Keyspace: "default", Key: "a", Value: types.JSON(`{"n":10}`), ExpectedVersion: &created.Version},
		{Keyspace: "default", Key: "b", IsDeleted: true, ExpectedPrecondition: mustFilter(t, "n = 2")},
		{Keyspace: "default", Key: "c", Value: types.JSON(`{"n":30}`), ExpectedVersion: new(uint64(0))},
		{Keyspace: "default", Key: "d", Value: types.JSON(`{"n":40}`)},
	}
	set, err := db.SetKVs(t.Context(), values)
	require.NoError(t, err)

	kvs, err := db.GetKVs(t.Context(), []types.KVGet{
		{Keyspace: "default", Key: "a"}, {Keyspace: "default", Key: "b"},
		{Keyspace: "default", Key: "c"}, {Keyspace: "default", Key: "d"},
	})
	require.NoError(t, err)
	stored := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		require.Equal(t, set.Version, kv.Version)
		stored[kv.Key] = string(kv.Value)
	}
	require.Equal(t, map[string]string{"a": `{"n":10}`, "c": `{"n":30}`, "d": `{"n":40}`}, stored)

	// none of them match anymore, reported in the order they were given
	_, err = db.SetKVs(t.Context(), values)
	require.Equal(t, []PreconditionFailure{
		{
			Keyspace: "default", Key: "a", CurrentVersion: set.Version,
			Reason: fmt.Sprintf("expected version %d differs from the current version %d", created.Version, set.Version),
		},
		{
			Keyspace: "default", Key: "b",
			Reason: "expected precondition cannot match, as the key does not exist",
		},
		{
			Keyspace: "default", Key: "c", CurrentVersion: set.Version,
			Reason: fmt.Sprintf("expected a new key, but it already exists at version %d", set.Version),
		},
	}, requirePreconditionFailed(t, err))
}

func TestSet_ExpectedVersion_MissingKey(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	for _, isDeleted := range []bool{false, true} {
		value := types.KVSet{Keyspace: "default", Key: "key", IsDeleted: isDeleted, ExpectedVersion: new(uint64(7))}
		if !isDeleted {
			value.Value = types.JSON(`{}`)
		}

		_, err := db.SetKVs(t.Context(), []types.KVSet{value})
		require.Equal(t, []PreconditionFailure{
			{Keyspace: "default", Key: "key", Reason: "expected version 7, but the key does not exist"},
		}, requirePreconditionFailed(t, err))
	}
}

// unlike ExpectedVersion, a precondition still matches after the key was written again with a matching value
func TestSet_ExpectedPrecondition_IgnoresVersion(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	set := func(db Database, value types.KVSet) (*SetResult, error) {
		value.Keyspace, value.Key = "jobs", "a"
		return db.SetKVs(t.Context(), []types.KVSet{value})
	}

	first, err := set(dbs[0], types.KVSet{Value: types.JSON(`{"status":"pending","n":1}`)})
	require.NoError(t, err)
	_, err = set(dbs[1], types.KVSet{Value: types.JSON(`{"status":"pending","n":2}`)})
	require.NoError(t, err)

	running := types.JSON(`{"status":"running"}`)
	_, err = set(dbs[0], types.KVSet{Value: running, ExpectedVersion: &first.Version})
	requirePreconditionFailed(t, err)
	_, err = set(dbs[0], types.KVSet{Value: running, ExpectedPrecondition: mustFilter(t, `status = "pending"`)})
	require.NoError(t, err)
}

// each key is checked with its own filter and value, also when only the keyspace differs
func TestSet_ExpectedPrecondition_SameKeyInDifferentKeyspaces(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	_, err := db.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "first", Key: "key", Value: types.JSON(`{"n":1}`)},
		{Keyspace: "second", Key: "key", Value: types.JSON(`{"n":2}`)},
	})
	require.NoError(t, err)

	set := func(first string, second string) error {
		_, err := db.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "first", Key: "key", Value: types.JSON(`{"n":1}`), ExpectedPrecondition: mustFilter(t, first)},
			{Keyspace: "second", Key: "key", Value: types.JSON(`{"n":2}`), ExpectedPrecondition: mustFilter(t, second)},
		})
		return err
	}
	require.NoError(t, set("n = 1", "n = 2"))
	require.Len(t, requirePreconditionFailed(t, set("n = 2", "n = 1")), 2)

	failures := requirePreconditionFailed(t, set("n = 1", "n = 1"))
	require.Len(t, failures, 1)
	require.Equal(t, "second", failures[0].Keyspace)
}

func TestSet_ExpectedPrecondition_Within(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	now := time.Now().UTC()
	_, err := db.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "recent", Value: toJson(t, map[string]any{"at": now.Format(time.RFC3339)})},
		{Keyspace: "default", Key: "old", Value: toJson(t, map[string]any{"at": now.Add(-2 * time.Hour).Format(time.RFC3339)})},
	})
	require.NoError(t, err)

	filter := mustFilter(t, "at within 1 hours")
	_, err = db.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "recent", IsDeleted: true, ExpectedPrecondition: filter},
		{Keyspace: "default", Key: "old", IsDeleted: true, ExpectedPrecondition: filter},
	})
	failures := requirePreconditionFailed(t, err)
	require.Len(t, failures, 1)
	require.Equal(t, "old", failures[0].Key)

	_, err = db.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "recent", IsDeleted: true, ExpectedPrecondition: filter},
	})
	require.NoError(t, err)
}

// even when both would match, and the other keys of the set are not written either
func TestSet_ExpectedPrecondition_WithExpectedVersionWritesNothing(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	created, err := db.SetKVs(t.Context(), []types.KVSet{{Keyspace: "default", Key: "a", Value: types.JSON(`{"n":1}`)}})
	require.NoError(t, err)

	_, err = db.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "b", Value: types.JSON(`{"n":2}`)},
		{
			Keyspace: "default", Key: "a", Value: types.JSON(`{"n":2}`),
			ExpectedVersion: &created.Version, ExpectedPrecondition: mustFilter(t, "n = 1"),
		},
	})
	require.ErrorContains(t, err, "not both")
	require.True(t, isUserErr(err), err)

	kvs, err := db.GetKVs(t.Context(), []types.KVGet{{Keyspace: "default", Key: "a"}, {Keyspace: "default", Key: "b"}})
	require.NoError(t, err)
	require.Len(t, kvs, 1)
	require.Equal(t, created.Version, kvs[0].Version)
	require.Equal(t, `{"n":1}`, string(kvs[0].Value))
}

func TestPreconditionError_ShowsEveryKey(t *testing.T) {
	t.Parallel()

	err := &PreconditionError{Failures: []PreconditionFailure{{Keyspace: "ks", Key: "key0", Reason: "reason0"}}}
	require.EqualError(t, err, "precondition failed for ks/key0: reason0")

	for i := 1; i < 100; i++ {
		err.Failures = append(err.Failures, PreconditionFailure{
			Keyspace: "ks", Key: fmt.Sprintf("key%d", i), Reason: fmt.Sprintf("reason%d", i),
		})
	}
	require.Contains(t, err.Error(), "precondition failed for ks/key0: reason0; ks/key1: reason1; ")
	require.Equal(t, 100, strings.Count(err.Error(), "ks/key"))
}
