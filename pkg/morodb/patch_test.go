package morodb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bytedance/sonic"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

const writeTimestampMarker = `{"morodb_internal":true,"type":"write_timestamp"}`

func patchSet(path, value string) types.PatchOp {
	return types.PatchOp{Op: types.PatchSet, Path: path, Value: types.JSON(value)}
}

func patchRemove(path string) types.PatchOp {
	return types.PatchOp{Op: types.PatchRemove, Path: path}
}

func patchIncrement(path, amount string) types.PatchOp {
	return types.PatchOp{Op: types.PatchIncrement, Path: path, Value: types.JSON(amount)}
}

func requirePatch(t testing.TB, db Database, key types.KVGet, ops ...types.PatchOp) uint64 {
	t.Helper()
	res, err := db.PatchKVs(t.Context(), []types.KVPatch{{Keyspace: key.Keyspace, Key: key.Key, Ops: ops}})
	require.NoError(t, err)
	require.Len(t, res.Values, 1)
	require.Equal(t, res.Version, res.Values[0].Version)
	return res.Version
}

func requireGet(t testing.TB, db Database, key types.KVGet) types.KV {
	t.Helper()
	kvs, err := db.GetKVs(t.Context(), []types.KVGet{key})
	require.NoError(t, err)
	require.Len(t, kvs, 1)
	return kvs[0]
}

// the state of the keys is once in the log and once in the blocks
func TestPatch(t *testing.T) {
	t.Parallel()

	for _, state := range []string{"log", "blocks"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()

			dbs := NewDatabases(t, 2)
			alice, bob := types.KVGet{Keyspace: "users", Key: "alice"}, types.KVGet{Keyspace: "users", Key: "bob"}
			deleted, missing := types.KVGet{Keyspace: "users", Key: "deleted"}, types.KVGet{Keyspace: "other", Key: "missing"}
			requireSet(t, dbs[0], []types.KVSet{
				{Keyspace: alice.Keyspace, Key: alice.Key, Value: types.JSON(`{"name":"Alice","logins":4,"tags":["dev"],"legacy":true,"score":1.0}`)},
				{Keyspace: bob.Keyspace, Key: bob.Key, Value: types.JSON(`{"n":1}`)},
				{Keyspace: deleted.Keyspace, Key: deleted.Key, Value: types.JSON(`{"n":1}`)},
				// to have enough to compact
				{Keyspace: "pad", Key: "key", Value: toJson(t, map[string]any{"pad": strings.Repeat("x", 200)})},
			})
			requireSet(t, dbs[0], []types.KVSet{{Keyspace: deleted.Keyspace, Key: deleted.Key, IsDeleted: true}})
			if state == "blocks" {
				requireCompact(t, dbs[0], defaultCompactionConfig)
			}

			version := requirePatch(t, dbs[1], alice,
				patchSet("address.city", `"Sofia"`), patchIncrement("logins", `1`), patchRemove("legacy"))
			requireValue(t, dbs[0], alice, version, `{"name":"Alice","logins":5,"tags":["dev"],"score":1.0,"address":{"city":"Sofia"}}`)

			// several keys under one version, missing ones start from {}
			res, err := dbs[0].PatchKVs(t.Context(), []types.KVPatch{
				{Keyspace: alice.Keyspace, Key: alice.Key, Ops: []types.PatchOp{patchSet("tags[1]", `"admin"`)}},
				{Keyspace: deleted.Keyspace, Key: deleted.Key, Ops: []types.PatchOp{patchIncrement("n", `7`)}},
				{Keyspace: missing.Keyspace, Key: missing.Key, Ops: []types.PatchOp{patchRemove("legacy")}},
			})
			require.NoError(t, err)
			require.Greater(t, res.Version, version)
			requireValue(t, dbs[1], alice, res.Version, `{"name":"Alice","logins":5,"tags":["dev","admin"],"score":1.0,"address":{"city":"Sofia"}}`)
			requireValue(t, dbs[1], deleted, res.Version, `{"n":7}`)
			requireValue(t, dbs[1], missing, res.Version, `{}`)

			// one that changes nothing is written as well
			version = requirePatch(t, dbs[0], bob, patchRemove("legacy"))
			require.Greater(t, version, res.Version)
			requireValue(t, dbs[1], bob, version, `{"n":1}`)
		})
	}
}

// every key that failed is reported and nothing is written
func TestPatch_DoesNotFit(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	a, b, c := types.KVGet{Keyspace: "ks", Key: "a"}, types.KVGet{Keyspace: "ks", Key: "b"}, types.KVGet{Keyspace: "ks", Key: "c"}
	created, err := db.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: a.Keyspace, Key: a.Key, Value: types.JSON(`{"n":1,"name":"x"}`)},
		{Keyspace: b.Keyspace, Key: b.Key, Value: types.JSON(`{"n":1}`)},
	})
	require.NoError(t, err)

	_, err = db.PatchKVs(t.Context(), []types.KVPatch{
		{Keyspace: a.Keyspace, Key: a.Key, Ops: []types.PatchOp{patchIncrement("n", `1`), patchIncrement("name", `1`)}},
		{Keyspace: b.Keyspace, Key: b.Key, Ops: []types.PatchOp{patchIncrement("n", `1`)}},
		{Keyspace: c.Keyspace, Key: c.Key, Ops: []types.PatchOp{patchSet("tags[3]", `1`)}},
	})
	require.Equal(t, []PreconditionFailure{
		{Keyspace: "ks", Key: "a", CurrentVersion: created.Version, Reason: "operation 1 (increment name) does not fit: the current value is not a number"},
		{Keyspace: "ks", Key: "c", Reason: "operation 0 (set tags[3]) does not fit: the index is beyond the end of the array"},
	}, requirePreconditionFailed(t, err))

	requireValue(t, db, a, created.Version, `{"n":1,"name":"x"}`)
	requireValue(t, db, b, created.Version, `{"n":1}`)
	requireMissing(t, db, c)
}

func TestPatch_Conditions(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	key := types.KVGet{Keyspace: "ks", Key: "a"}
	patch := func(version *uint64, precondition string, ops ...types.PatchOp) (*PatchResult, error) {
		patch := types.KVPatch{Keyspace: key.Keyspace, Key: key.Key, ExpectedVersion: version, Ops: ops}
		if precondition != "" {
			patch.ExpectedPrecondition = mustFilter(t, precondition)
		}
		return db.PatchKVs(t.Context(), []types.KVPatch{patch})
	}
	increment := patchIncrement("n", `1`)

	// none of these creates the key
	_, err := patch(new(uint64(7)), "", increment)
	requirePreconditionFailed(t, err)
	_, err = patch(nil, "n not present", increment)
	requirePreconditionFailed(t, err)
	requireMissing(t, db, key)

	// only create
	created, err := patch(new(uint64(0)), "", increment)
	require.NoError(t, err)
	_, err = patch(new(uint64(0)), "", increment)
	requirePreconditionFailed(t, err)
	requireValue(t, db, key, created.Version, `{"n":1}`)

	// checked against the value before the patch
	updated, err := patch(nil, "n = 1", increment, patchSet("tags", `["a"]`))
	require.NoError(t, err)
	_, err = patch(nil, "n = 1", increment)
	requirePreconditionFailed(t, err)
	requireValue(t, db, key, updated.Version, `{"n":2,"tags":["a"]}`)

	// an index is only used when its element is the expected one
	requirePatch(t, db, key, patchSet("tags", `["new","a"]`))
	_, err = patch(nil, `tags[0] = "a"`, patchRemove("tags[0]"))
	requirePreconditionFailed(t, err)
	removed, err := patch(nil, `tags[1] = "a"`, patchRemove("tags[1]"))
	require.NoError(t, err)
	requireValue(t, db, key, removed.Version, `{"n":2,"tags":["new"]}`)

	// a failed condition is reported before a patch that does not fit
	_, err = patch(nil, "n = 100", patchIncrement("tags", `1`))
	failures := requirePreconditionFailed(t, err)
	require.Contains(t, failures[0].Reason, "does not match the expected precondition")
}

func TestPatch_Invalid(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	withOps := func(ops ...types.PatchOp) []types.KVPatch {
		return []types.KVPatch{{Keyspace: "ks", Key: "a", Ops: ops}}
	}

	for _, tc := range []struct {
		name     string
		patches  []types.KVPatch
		expected string
	}{
		{"no patches", nil, "at least one patch"},
		{"no operations", withOps(), "at least one operation"},
		{"empty path", withOps(patchSet("", `{}`)), "expected a field name"},
		{"starts with an index", withOps(patchRemove("[0]")), "expected a field name"},
		{"negative index", withOps(patchRemove("tags[-1]")), "non-negative integer"},
		{"fan-out", withOps(patchSet("orders[].status", `"paid"`)), "single place"},
		{"name that needs quotes", withOps(patchSet("first-name", `"A"`)), "invalid path"},
		{"digits", withOps(patchSet("42", `"A"`)), "invalid path"},
		{"json pointer", withOps(patchSet("/address/city", `"Sofia"`)), "invalid path"},
		{"too many parts", withOps(patchSet(strings.Repeat("a.", 100)+"a", `1`)), "more than 100 parts"},
		{"marker under a repeated name", withOps(patchSet("x", `[{"a":1,"a":`+writeVersionMarker+`}]`)), `the field name "a" is repeated`},
		{"marker with an unknown type", withOps(patchSet("x", `{"morodb_internal":true,"type":"vektor"}`)), `at x has the unknown type "vektor"`},
		{"vector in an array", withOps(patchRemove("a"), patchSet("chunks[0]", vectorMarker(`[1]`))), "invalid operation 1 for key: a: invalid value: invalid vector at chunks[0]: it cannot be inside an array"},
		{"invalid vector", withOps(patchSet("v", vectorMarker(`["1"]`))), "invalid vector at v: element 0 is not a number"},
		{"second operation", withOps(patchRemove("a"), patchRemove("a..b")), "invalid path of operation 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.PatchKVs(t.Context(), tc.patches)
			require.ErrorContains(t, err, tc.expected)
			require.True(t, isUserErr(err), err)
		})
	}
	requireMissing(t, db, types.KVGet{Keyspace: "ks", Key: "a"})
}

func TestPatch_ResultTooLarge(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	key := types.KVGet{Keyspace: "ks", Key: "a"}
	half := `"` + strings.Repeat("x", 9<<20) + `"`

	version := requirePatch(t, db, key, patchSet("a", half))
	_, err := db.PatchKVs(t.Context(), []types.KVPatch{{Keyspace: key.Keyspace, Key: key.Key, Ops: []types.PatchOp{patchSet("b", half)}}})
	failures := requirePreconditionFailed(t, err)
	require.Equal(t, "value too large", failures[0].Reason)
	require.Equal(t, version, failures[0].CurrentVersion)
}

func TestApplyPatches_Limits(t *testing.T) {
	t.Parallel()

	patches, err := parsePatches([]types.KVPatch{{Keyspace: "ks", Key: "a", Ops: []types.PatchOp{patchSet("a", `1`)}}})
	require.NoError(t, err)

	// "ks", "a" and {"a":1}
	const size = 10
	values, err := applyPatches(t.Context(), patches, nil, nil, types.MaxSetRequestSize-size)
	require.NoError(t, err)
	require.Len(t, values, 1)

	_, err = applyPatches(t.Context(), patches, nil, nil, types.MaxSetRequestSize-size+1)
	require.True(t, isUserErr(err), err)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = applyPatches(ctx, patches, nil, nil, 0)
	require.ErrorIs(t, err, context.Canceled)
}

func TestPatch_Expiry(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	key := types.KVGet{Keyspace: "ks", Key: "a"}
	set := types.KVSet{Keyspace: key.Keyspace, Key: key.Key, Value: types.JSON(`{"n":1}`), ExpiresAt: benchmarkDay}
	requireSet(t, db, []types.KVSet{set})
	original := requireGet(t, db, key).ExpiresAt
	require.NotNil(t, original)

	// kept, and not counted again from the time of the patch
	sleepUntilExpired(1)
	requirePatch(t, db, key, patchIncrement("n", `1`))
	require.Equal(t, original, requireGet(t, db, key).ExpiresAt)

	// a set is different, it removes the expiry
	requireSet(t, db, []types.KVSet{{Keyspace: key.Keyspace, Key: key.Key, Value: types.JSON(`{"n":1}`)}})
	requirePatch(t, db, key, patchIncrement("n", `1`))
	require.Nil(t, requireGet(t, db, key).ExpiresAt)

	// an expired key starts from {} and has no expiry
	set.ExpiresAt = &expiremarker.ExpireMarker{TTL: new(uint64(1))}
	requireSet(t, db, []types.KVSet{set})
	waitExpired(t, db, set)
	version := requirePatch(t, db, key, patchSet("x", `1`))
	requireValue(t, db, key, version, `{"x":1}`)
	require.Nil(t, requireGet(t, db, key).ExpiresAt)
}

func TestPatch_WriteTimestamp(t *testing.T) {
	t.Parallel()

	type document struct {
		Created string   `json:"created"`
		Updated string   `json:"updated"`
		Seen    []string `json:"seen"`
	}

	db := NewDatabases(t, 1)[0]
	key := types.KVGet{Keyspace: "ks", Key: "a"}
	get := func() document {
		return fromJson[document](t, requireGet(t, db, key).Value)
	}

	requirePatch(t, db, key, patchSet("created", writeTimestampMarker), patchSet("seen[0]", writeTimestampMarker),
		// to have enough to compact
		patchSet("pad", strconv.Quote(strings.Repeat("x", 200))))
	first := get()
	require.True(t, isValidRFC3339(first.Created))
	require.Equal(t, []string{first.Created}, first.Seen)

	sleepUntilExpired(1)
	requireCompact(t, db, defaultCompactionConfig)

	requirePatch(t, db, key, patchSet("updated", writeTimestampMarker), patchSet("seen[1]", writeTimestampMarker))
	second := get()
	require.Equal(t, first.Created, second.Created, "an older timestamp must not change")
	require.True(t, isValidRFC3339(second.Updated))
	require.NotEqual(t, first.Created, second.Updated)
	require.Equal(t, []string{first.Created, second.Updated}, second.Seen)

	// the whole document is stored as it is
	whole := types.KVGet{Keyspace: "ks", Key: "whole"}
	res, err := db.PatchKVs(t.Context(), []types.KVPatch{{Keyspace: whole.Keyspace, Key: whole.Key, Ops: []types.PatchOp{
		patchSet("morodb_internal", `true`), patchSet("type", `"write_timestamp"`),
	}}})
	require.NoError(t, err)
	require.JSONEq(t, writeTimestampMarker, string(res.Values[0].Value))
	requireValue(t, db, whole, res.Version, writeTimestampMarker)
}

// what is returned is the same as a get at that version
func TestPatch_ReturnValues(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	requireSet(t, db, []types.KVSet{
		{Keyspace: "ks", Key: "expiring", Value: types.JSON(`{"n":1}`), ExpiresAt: benchmarkDay},
		{Keyspace: "ks", Key: "existing", Value: types.JSON(`{"n":1}`)},
	})

	res, err := db.PatchKVs(t.Context(), []types.KVPatch{
		// not in the order of a get
		{Keyspace: "ks", Key: "timestamp", Ops: []types.PatchOp{patchSet("at", writeTimestampMarker)}},
		{Keyspace: "ks", Key: "new", Ops: []types.PatchOp{patchIncrement("n", `1`)}},
		{Keyspace: "ks", Key: "expiring", Ops: []types.PatchOp{patchIncrement("n", `1`)}},
		{Keyspace: "ks", Key: "existing", Ops: []types.PatchOp{patchRemove("missing")}},
	})
	require.NoError(t, err)
	require.Len(t, res.Values, 4)
	for _, kv := range res.Values {
		require.Equal(t, res.Version, kv.Version)
		require.Equal(t, requireGet(t, db, types.KVGet{Keyspace: kv.Keyspace, Key: kv.Key}), kv)
	}
	require.Equal(t, "timestamp", res.Values[0].Key)
	require.Equal(t, `{"n":2}`, string(res.Values[2].Value))
	require.NotNil(t, res.Values[2].ExpiresAt)
}

// failingStat fails the next stat of an object that exists once it is armed, which is how the time of a write is read
type failingStat struct {
	*memoryObjectStorage

	armed atomic.Bool
}

func (f *failingStat) StatObject(ctx context.Context, objectName string) (*objectstorage.DetailedObjectInfo, error) {
	info, err := f.memoryObjectStorage.StatObject(ctx, objectName)
	// a sync looks for the next log, which does not exist
	if err == nil && f.armed.CompareAndSwap(true, false) {
		return nil, fmt.Errorf("stat is not available")
	}
	return info, err
}

// the write is stored, so it succeeds also when its time cannot be read
func TestPatch_ReturnValuesWithoutTime(t *testing.T) {
	t.Parallel()

	if objectStorageURL != nil {
		t.Skip("needs the object storage in memory")
	}

	client := &failingStat{memoryObjectStorage: NewMemoryObjectStorage(false)}
	db, err := Open(t.Context(), ObjectStorageConfig{}, WithDataDirectory(t.TempDir()), withCustomObjectStorageClient(client),
		WithPeriodicSyncer(PeriodicSyncerConfig{Enabled: false, Interval: 15 * time.Minute}))
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, db.Close(context.Background()))
	})

	key, checked := types.KVGet{Keyspace: "ks", Key: "a"}, types.KVGet{Keyspace: "ks", Key: "checked"}
	requirePatch(t, db, checked, patchSet("n", `1`))
	// syncs the log, as its stat would fail otherwise
	requireGet(t, db, checked)

	client.armed.Store(true)
	res, err := db.PatchKVs(t.Context(), []types.KVPatch{
		{Keyspace: key.Keyspace, Key: key.Key, Ops: []types.PatchOp{patchSet("at", writeTimestampMarker)}},
	})
	require.NoError(t, err)
	require.NotZero(t, res.Version)
	require.Empty(t, res.Values)

	require.False(t, client.armed.Load(), "the time was not read")

	require.Equal(t, res.Version, requireGet(t, db, key).Version)

	client.armed.Store(true)
	transacted, err := db.TransactKVs(t.Context(), []types.KVCheck{{Keyspace: checked.Keyspace, Key: checked.Key, MustExist: true}},
		[]types.KVWrite{{Keyspace: "ks", Key: "b", Value: types.JSON(`{}`), ExpiresAt: benchmarkDay}}, nil, WithTransactReturnValues())
	require.NoError(t, err)
	require.Greater(t, transacted.Version, res.Version)
	require.Empty(t, transacted.Values)

	require.False(t, client.armed.Load(), "the time was not read")
	require.Equal(t, transacted.Version, requireGet(t, db, types.KVGet{Keyspace: "ks", Key: "b"}).Version)
}

// no increment is lost, and every caller gets a number of its own
func TestPatch_ConcurrentIncrements(t *testing.T) {
	t.Parallel()

	const workers, increments = 4, 25

	dbs := NewDatabases(t, 2)
	var mu sync.Mutex
	var results []types.KV
	var errs []error

	var wg sync.WaitGroup
	for worker := range workers {
		db := dbs[worker%len(dbs)]
		wg.Go(func() {
			for range increments {
				res, err := db.PatchKVs(t.Context(), []types.KVPatch{
					{Keyspace: "ks", Key: "counter", Ops: []types.PatchOp{patchIncrement("n", `1`)}},
				})

				mu.Lock()
				if err != nil {
					errs = append(errs, err)
				} else {
					results = append(results, res.Values...)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	require.Empty(t, errs)
	require.Len(t, results, workers*increments)

	numbers := make([]int, 0, len(results))
	for _, kv := range results {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(string(kv.Value), `{"n":`), "}"))
		require.NoError(t, err)
		numbers = append(numbers, n)
	}
	slices.Sort(numbers)
	for i, n := range numbers {
		require.Equal(t, i+1, n)
	}
}

// adding to the end of an array with a condition on the position loses no element
func TestPatch_ConcurrentAppends(t *testing.T) {
	t.Parallel()

	const workers, elements = 4, 8

	dbs := NewDatabases(t, 2)
	key := types.KVGet{Keyspace: "ks", Key: "list"}
	requireSet(t, dbs[0], []types.KVSet{{Keyspace: key.Keyspace, Key: key.Key, Value: types.JSON(`{"list":[]}`)}})

	type document struct {
		List []string `json:"list"`
	}

	add := func(db Database, element string) error {
		for {
			kvs, err := db.GetKVs(t.Context(), []types.KVGet{key})
			if err != nil {
				return err
			}

			var current document
			if err = sonic.Unmarshal(kvs[0].Value, &current); err != nil {
				return err
			}
			path := fmt.Sprintf("list[%d]", len(current.List))
			filter, err := jqf.Parse(path + " not present")
			if err != nil {
				return err
			}

			_, err = db.PatchKVs(t.Context(), []types.KVPatch{{
				Keyspace: key.Keyspace, Key: key.Key,
				ExpectedPrecondition: filter,
				Ops:                  []types.PatchOp{patchSet(path, strconv.Quote(element))},
			}})
			if dbErr, ok := errors.AsType[*Error](err); ok && dbErr.IsPreconditionFailed() {
				// another one was first
				continue
			}
			return err
		}
	}

	var wg sync.WaitGroup
	errs := make(chan error, workers*elements)
	for worker := range workers {
		db := dbs[worker%len(dbs)]
		wg.Go(func() {
			for element := range elements {
				errs <- add(db, fmt.Sprintf("%d-%d", worker, element))
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	list := fromJson[document](t, requireGet(t, dbs[0], key).Value).List
	require.Len(t, list, workers*elements)
	slices.Sort(list)
	require.Len(t, slices.Compact(list), workers*elements)
}

func TestTransact_Patches(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	stock, order := types.KVGet{Keyspace: "stock", Key: "book"}, types.KVGet{Keyspace: "orders", Key: "42"}
	draft, customer := types.KVGet{Keyspace: "drafts", Key: "42"}, types.KVGet{Keyspace: "customers", Key: "alice"}
	created, err := db.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: stock.Keyspace, Key: stock.Key, Value: types.JSON(`{"left":1}`), ExpiresAt: benchmarkDay},
		{Keyspace: draft.Keyspace, Key: draft.Key, Value: types.JSON(`{}`)},
		{Keyspace: customer.Keyspace, Key: customer.Key, Value: types.JSON(`{"status":"active"}`)},
	})
	require.NoError(t, err)

	buy := func() (*TransactResult, error) {
		return db.TransactKVs(t.Context(),
			[]types.KVCheck{
				// the value before the patch is checked
				{Keyspace: stock.Keyspace, Key: stock.Key, ExpectedPrecondition: mustFilter(t, "left > 0")},
				{Keyspace: customer.Keyspace, Key: customer.Key, MustExist: true},
			},
			[]types.KVWrite{
				{Keyspace: draft.Keyspace, Key: draft.Key, IsDeleted: true},
				{Keyspace: order.Keyspace, Key: order.Key, Value: types.JSON(`{"at":` + writeTimestampMarker + `}`)},
			},
			[]types.KVPatchWrite{{Keyspace: stock.Keyspace, Key: stock.Key, Ops: []types.PatchOp{patchIncrement("left", `-1`)}}},
			WithTransactReturnValues())
	}

	res, err := buy()
	require.NoError(t, err)
	require.Greater(t, res.Version, created.Version)

	// the deleted and the checked key are left out
	require.Equal(t, []types.KV{requireGet(t, db, order), requireGet(t, db, stock)}, res.Values)
	requireValue(t, db, stock, res.Version, `{"left":0}`)
	require.NotNil(t, res.Values[1].ExpiresAt, "a patch keeps the expiry")
	requireMissing(t, db, draft)
	requireValue(t, db, customer, created.Version, `{"status":"active"}`)

	_, err = buy()
	requirePreconditionFailed(t, err)
	requireValue(t, db, stock, res.Version, `{"left":0}`)

	// a patch that does not fit writes nothing, also not the rest of the transaction
	_, err = db.TransactKVs(t.Context(),
		[]types.KVCheck{{Keyspace: customer.Keyspace, Key: customer.Key, MustExist: true}},
		[]types.KVWrite{{Keyspace: draft.Keyspace, Key: draft.Key, Value: types.JSON(`{}`)}},
		[]types.KVPatchWrite{{Keyspace: customer.Keyspace, Key: customer.Key, Ops: []types.PatchOp{patchIncrement("status", `1`)}}})
	failures := requirePreconditionFailed(t, err)
	require.Equal(t, customer.Key, failures[0].Key)
	require.Equal(t, created.Version, failures[0].CurrentVersion)
	requireMissing(t, db, draft)

	// only patches: change, but never create
	missing := types.KVGet{Keyspace: "ks", Key: "missing"}
	increment := func(check types.KVCheck) (*TransactResult, error) {
		check.Keyspace, check.Key = missing.Keyspace, missing.Key
		return db.TransactKVs(t.Context(), []types.KVCheck{check}, nil,
			[]types.KVPatchWrite{{Keyspace: missing.Keyspace, Key: missing.Key, Ops: []types.PatchOp{patchIncrement("n", `1`)}}})
	}
	_, err = increment(types.KVCheck{MustExist: true})
	requirePreconditionFailed(t, err)
	requireMissing(t, db, missing)

	_, err = increment(types.KVCheck{ExpectedVersion: new(uint64(0))})
	require.NoError(t, err)
	res, err = increment(types.KVCheck{MustExist: true})
	require.NoError(t, err)
	require.Empty(t, res.Values)
	requireValue(t, db, missing, res.Version, `{"n":2}`)
}

// the returned values do not share memory with the request
func TestTransact_ReturnValuesAreCopied(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	value := types.JSON(`{"n":1}`)
	res, err := db.TransactKVs(t.Context(), []types.KVCheck{{Keyspace: "ks", Key: "a", ExpectedVersion: new(uint64(0))}},
		[]types.KVWrite{{Keyspace: "ks", Key: "a", Value: value}}, nil, WithTransactReturnValues())
	require.NoError(t, err)
	copy(value, `{"x":9}`)
	require.Equal(t, `{"n":1}`, string(res.Values[0].Value))
}

func TestTransact_PatchesInvalid(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	checks := func(count int) []types.KVCheck {
		res := make([]types.KVCheck, 0, count)
		for i := range count {
			res = append(res, types.KVCheck{Keyspace: "checked", Key: strconv.Itoa(i), MustExist: true})
		}
		return res
	}
	patch := types.KVPatchWrite{Keyspace: "ks", Key: "a", Ops: []types.PatchOp{patchSet("a", `1`)}}

	for _, tc := range []struct {
		name     string
		checks   []types.KVCheck
		writes   []types.KVWrite
		patches  []types.KVPatchWrite
		expected string
	}{
		{"no checks", nil, nil, []types.KVPatchWrite{patch}, "at least one check"},
		{"nothing to write", checks(1), nil, nil, "at least one write or patch"},
		{"written and patched", checks(1), []types.KVWrite{{Keyspace: "ks", Key: "a", IsDeleted: true}}, []types.KVPatchWrite{patch}, "either written or patched"},
		{"patched twice", checks(1), nil, []types.KVPatchWrite{patch, patch}, "duplicate key"},
		{"path", checks(1), nil, []types.KVPatchWrite{{Keyspace: "ks", Key: "a", Ops: []types.PatchOp{patchRemove("a[]")}}}, "single place"},
		{"too many keys to read", checks(10_240), nil, []types.KVPatchWrite{patch}, "at most 10240 keys"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.TransactKVs(t.Context(), tc.checks, tc.writes, tc.patches)
			require.ErrorContains(t, err, tc.expected)
			require.True(t, isUserErr(err), err)
		})
	}
}

func BenchmarkPatch(b *testing.B) {
	db := NewDatabases(b, 1, WithDisableVerbose())[0]
	patches := []types.KVPatch{{Keyspace: "ks", Key: "counter", Ops: []types.PatchOp{patchIncrement("n", `1`)}}}

	b.ReportAllocs()
	for b.Loop() {
		_, err := db.PatchKVs(b.Context(), patches)
		require.NoError(b, err)
	}
}
