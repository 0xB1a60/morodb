package morodb

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bytedance/sonic"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/maintenance"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

const (
	modelInstances = 3
	modelKeyspaces = 4
	modelKeys      = 12
)

type modelValue struct {
	version uint64

	n       int
	value   types.JSON
	expires bool
}

type modelState map[types.KVGet]modelValue

type modelSnapshot struct {
	read  types.SnapshotRead
	state modelState

	// a freeze is held by the instance that made it
	frozen bool
	owner  int
}

// modelCheck runs random operations on instances sharing one object storage, next to a map that does the same.
// The operations run one after another, so every instance must always return exactly what is in the map.
type modelCheck struct {
	t   *testing.T
	rnd *rand.Rand

	dbs []*DatabaseTestImpl

	state     modelState
	version   uint64
	snapshots []modelSnapshot
}

// TestModelCheck prints its seed when it fails, TESTS_MODEL_CHECK_SEED runs the same operations again
func TestModelCheck(t *testing.T) {
	t.Parallel()

	seed := currentConfig.ModelCheckSeed
	if seed == 0 {
		seed = rand.Uint64()
	}
	t.Logf("TESTS_MODEL_CHECK_SEED=%d", seed)

	m := &modelCheck{
		t:     t,
		rnd:   rand.New(rand.NewPCG(seed, 0)),
		dbs:   NewDatabases(t, modelInstances, WithDisableVerbose()),
		state: make(modelState),
	}

	operations := []struct {
		weight int
		run    func()
	}{
		{weight: 30, run: m.set},
		{weight: 10, run: m.setExpectedVersion},
		{weight: 10, run: m.setExpectedPrecondition},
		{weight: 10, run: m.getAndTransact},
		{weight: 10, run: m.transact},
		{weight: 10, run: m.patch},
		{weight: 3, run: m.concurrent},
		{weight: 20, run: m.get},
		{weight: 15, run: m.list},
		{weight: 5, run: m.takeSnapshot},
		{weight: 10, run: m.readSnapshot},
		{weight: 3, run: m.dropSnapshot},
		{weight: 3, run: m.changeSettings},
		{weight: 5, run: func() { m.compact(m.instance()) }},
		{weight: 2, run: m.garbageCollect},
		{weight: 2, run: m.reopen},
	}

	var weighted []func()
	for _, operation := range operations {
		weighted = append(weighted, slices.Repeat([]func(){operation.run}, operation.weight)...)
	}

	for range 500 {
		weighted[m.rnd.IntN(len(weighted))]()
	}

	m.dbs[0].OpenNew()
	for i := range m.dbs {
		m.checkAll(i)
	}
}

func (m *modelCheck) logf(format string, args ...any) {
	m.t.Helper()
	m.t.Logf("version %d: %s", m.version, fmt.Sprintf(format, args...))
}

func (m *modelCheck) instance() int {
	return m.rnd.IntN(len(m.dbs))
}

func (m *modelCheck) keyspace() string {
	return fmt.Sprintf("ks%d", m.rnd.IntN(modelKeyspaces))
}

func (m *modelCheck) key() types.KVGet {
	return types.KVGet{Keyspace: m.keyspace(), Key: fmt.Sprintf("key%02d", m.rnd.IntN(modelKeys))}
}

// keys returns up to 5 different keys
func (m *modelCheck) keys() []types.KVGet {
	var keys []types.KVGet
	for range 1 + m.rnd.IntN(5) {
		if key := m.key(); !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

func (m *modelCheck) value() modelValue {
	n := m.rnd.IntN(1000)

	size := m.rnd.IntN(50)
	// big enough to be compressed
	if m.rnd.IntN(5) == 0 {
		size = 1024 + m.rnd.IntN(4096)
	}
	return modelValue{n: n, value: modelJson(n, size), expires: m.rnd.IntN(4) == 0}
}

func modelJson(n int, size int) types.JSON {
	return types.JSON(fmt.Sprintf(`{"n":%d,"pad":%q}`, n, strings.Repeat("x", size)))
}

func (v modelValue) expiresAt() *expiremarker.ExpireMarker {
	if !v.expires {
		return nil
	}
	return &expiremarker.ExpireMarker{TTL: new(uint64(24 * 3600))}
}

// written checks the version of a write
func (m *modelCheck) written(version uint64) {
	m.t.Helper()
	require.Greater(m.t, version, m.version, "a write must get a new version")
	m.version = version
}

func (m *modelCheck) set() {
	i := m.instance()

	keys := m.keys()
	m.logf("set on %d: %v", i, keys)

	var sets []types.KVSet
	changes := make(modelState)
	for _, key := range keys {
		if m.rnd.IntN(3) == 0 {
			sets = append(sets, types.KVSet{Keyspace: key.Keyspace, Key: key.Key, IsDeleted: true})
			changes[key] = modelValue{}
			continue
		}
		value := m.value()
		sets = append(sets, types.KVSet{Keyspace: key.Keyspace, Key: key.Key, Value: value.value, ExpiresAt: value.expiresAt()})
		changes[key] = value
	}

	res, err := m.dbs[i].SetKVs(m.t.Context(), sets)
	require.NoError(m.t, err)
	m.written(res.Version)

	for key, value := range changes {
		m.apply(key, value)
	}
}

// apply writes the value at the current version, a value without a body is a delete
func (m *modelCheck) apply(key types.KVGet, value modelValue) {
	if value.value == nil {
		delete(m.state, key)
		return
	}
	value.version = m.version
	m.state[key] = value
}

func (m *modelCheck) setExpectedVersion() {
	i, key, value := m.instance(), m.key(), m.value()

	// 0 when the key does not exist
	expected := m.state[key].version
	isWrong := m.rnd.IntN(2) == 0
	if isWrong {
		expected += 1 + m.rnd.Uint64N(3)
	}
	m.logf("set on %d: %v with expected version %d, wrong: %t", i, key, expected, isWrong)

	res, err := m.dbs[i].SetKVs(m.t.Context(), []types.KVSet{{
		Keyspace: key.Keyspace, Key: key.Key, Value: value.value, ExpiresAt: value.expiresAt(), ExpectedVersion: &expected,
	}})
	if isWrong {
		require.Error(m.t, err)
		requirePreconditionFailed(m.t, err)
		return
	}
	require.NoError(m.t, err)
	m.written(res.Version)
	m.apply(key, value)
}

func (m *modelCheck) setExpectedPrecondition() {
	i, key, value := m.instance(), m.key(), m.value()

	// a key that does not exist never matches
	current, exist := m.state[key]
	expected := current.n
	isWrong := m.rnd.IntN(2) == 0
	if isWrong {
		expected++
	}
	m.logf("set on %d: %v with expected precondition n = %d, wrong: %t, exist: %t", i, key, expected, isWrong, exist)

	res, err := m.dbs[i].SetKVs(m.t.Context(), []types.KVSet{{
		Keyspace: key.Keyspace, Key: key.Key, Value: value.value, ExpiresAt: value.expiresAt(),
		ExpectedPrecondition: mustFilter(m.t, fmt.Sprintf("n = %d", expected)),
	}})
	if isWrong || !exist {
		failures := requirePreconditionFailed(m.t, err)
		require.Equal(m.t, current.version, failures[0].CurrentVersion)
		return
	}
	require.NoError(m.t, err)
	m.written(res.Version)
	m.apply(key, value)
}

// patch increments n of random keys, a key that does not exist starts from {}. One of them can not fit, then none is
// changed
func (m *modelCheck) patch() {
	i, keys := m.instance(), m.keys()
	isWrong := m.rnd.IntN(4) == 0
	m.logf("patch on %d: %v, must fail: %t", i, keys, isWrong)

	var patches []types.KVPatch
	changes := make(modelState)
	for _, key := range keys {
		amount := m.rnd.IntN(10)

		patch := types.KVPatch{Keyspace: key.Keyspace, Key: key.Key, Ops: []types.PatchOp{patchIncrement("n", strconv.Itoa(amount))}}
		current, exist := m.state[key]
		changed := modelValue{n: current.n + amount, expires: current.expires}
		changed.value = types.JSON(fmt.Sprintf(`{"n":%d}`, changed.n))
		if exist {
			changed.value = types.JSON(strings.Replace(string(current.value), fmt.Sprintf(`"n":%d`, current.n), fmt.Sprintf(`"n":%d`, changed.n), 1))
		}

		patches = append(patches, patch)
		changes[key] = changed
	}
	if isWrong {
		wrong := &patches[m.rnd.IntN(len(patches))]
		wrong.Ops = append(wrong.Ops, patchIncrement("n.x", `1`))
	}

	res, err := m.dbs[i].PatchKVs(m.t.Context(), patches)
	if isWrong {
		require.Len(m.t, requirePreconditionFailed(m.t, err), 1)
		return
	}
	require.NoError(m.t, err)
	m.written(res.Version)
	for key, value := range changes {
		m.apply(key, value)
	}
	m.requireKVs(m.state, keys, res.Values)
}

// getAndTransact writes one of the keys it has read, only if none of them has changed since
func (m *modelCheck) getAndTransact() {
	i, keys := m.instance(), m.keys()
	m.logf("get and transact on %d: %v", i, keys)

	value := m.value()
	target := keys[0]

	kvs, err := m.dbs[i].GetKVs(m.t.Context(), keys)
	require.NoError(m.t, err)
	m.requireKVs(m.state, keys, kvs)

	res, err := m.dbs[i].TransactKVs(m.t.Context(), checksOfRead(keys, kvs), []types.KVWrite{{
		Keyspace: target.Keyspace, Key: target.Key, Value: value.value, ExpiresAt: value.expiresAt(),
	}}, nil)
	require.NoError(m.t, err)
	m.written(res.Version)
	m.apply(target, value)
}

// checksOfRead requires every key to still be as it was read, a key that was not found must still not exist
func checksOfRead(keys []types.KVGet, kvs []types.KV) []types.KVCheck {
	versions := make(map[types.KVGet]uint64, len(kvs))
	for _, kv := range kvs {
		versions[types.KVGet{Keyspace: kv.Keyspace, Key: kv.Key}] = kv.Version
	}

	checks := make([]types.KVCheck, 0, len(keys))
	for _, key := range keys {
		checks = append(checks, types.KVCheck{Keyspace: key.Keyspace, Key: key.Key, ExpectedVersion: new(versions[key])})
	}
	return checks
}

// transact checks and writes random keys, which can be the same ones
func (m *modelCheck) transact() {
	i, checked, written := m.instance(), m.keys(), m.keys()

	var checks []types.KVCheck
	var failed []types.KVGet
	mustBeNew := make(map[types.KVGet]bool)
	for _, key := range checked {
		current, exist := m.state[key]
		isWrong := m.rnd.IntN(4) == 0

		check := types.KVCheck{Keyspace: key.Keyspace, Key: key.Key}
		holds := !isWrong
		switch m.rnd.IntN(3) {
		case 0:
			// 0 when the key does not exist
			expected := current.version
			if isWrong {
				expected += 1 + m.rnd.Uint64N(3)
			}
			check.ExpectedVersion = &expected
			mustBeNew[key] = expected == 0
		case 1:
			expected := current.n
			if isWrong {
				expected++
			}
			check.ExpectedPrecondition = mustFilter(m.t, fmt.Sprintf("n = %d", expected))
			holds = holds && exist
		default:
			check.MustExist = true
			holds = exist
		}

		checks = append(checks, check)
		if !holds {
			failed = append(failed, key)
		}
	}

	var writes []types.KVWrite
	changes := make(modelState)
	for _, key := range written {
		// deleting a key that must not exist is not valid
		if m.rnd.IntN(3) == 0 && !mustBeNew[key] {
			writes = append(writes, types.KVWrite{Keyspace: key.Keyspace, Key: key.Key, IsDeleted: true})
			changes[key] = modelValue{}
			continue
		}
		value := m.value()
		writes = append(writes, types.KVWrite{Keyspace: key.Keyspace, Key: key.Key, Value: value.value, ExpiresAt: value.expiresAt()})
		changes[key] = value
	}
	m.logf("transact on %d: checked %v, written %v, must fail: %v", i, checked, written, failed)

	res, err := m.dbs[i].TransactKVs(m.t.Context(), checks, writes, nil)
	if len(failed) != 0 {
		failures := requirePreconditionFailed(m.t, err)
		require.Len(m.t, failures, len(failed))
		for j, key := range failed {
			require.Equal(m.t, key.Keyspace, failures[j].Keyspace)
			require.Equal(m.t, key.Key, failures[j].Key)
			require.Equal(m.t, m.state[key].version, failures[j].CurrentVersion)
		}
		return
	}
	require.NoError(m.t, err)
	m.written(res.Version)
	for key, value := range changes {
		m.apply(key, value)
	}
}

// concurrent increments one counter from every instance at once, while each also writes its own key and one of them
// can compact. An increment fails when another one was stored after its read, all others must be applied exactly once
func (m *modelCheck) concurrent() {
	const attempts = 3

	counter := types.KVGet{Keyspace: "counter", Key: "counter"}
	isCompacting := m.rnd.IntN(2) == 0
	m.logf("concurrent, compacting: %t", isCompacting)

	type write struct {
		key     types.KVGet
		value   modelValue
		version uint64
	}
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		writes []write
		errs   []error
	)
	done := func(w write, res *SetResult, err error) {
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs = append(errs, err)
			return
		}
		w.version = res.Version
		writes = append(writes, w)
	}

	for i, db := range m.dbs {
		own := types.KVGet{Keyspace: "own", Key: fmt.Sprintf("own%d", i)}
		value := m.value()

		wg.Go(func() {
			for range attempts {
				incremented, res, err := m.increment(db, counter)
				if dbErr, ok := errors.AsType[*Error](err); ok && dbErr.IsPreconditionFailed() {
					continue
				}
				done(write{key: counter, value: incremented}, res, err)
			}
		})
		wg.Go(func() {
			res, err := db.SetKVs(m.t.Context(), []types.KVSet{{
				Keyspace: own.Keyspace, Key: own.Key, Value: value.value, ExpiresAt: value.expiresAt(),
			}})
			done(write{key: own, value: value}, res, err)
		})
	}
	if isCompacting {
		db := m.dbs[m.instance()]
		cfg := m.compactionConfig()
		wg.Go(func() {
			if _, err := db.maintenanceClient.Compact(m.t.Context(), cfg); err != nil {
				mu.Lock()
				defer mu.Unlock()
				errs = append(errs, err)
			}
		})
	}
	wg.Wait()
	require.Empty(m.t, errs)

	before, incremented := m.state[counter].n, 0

	// the versions are the order in which they were stored
	slices.SortFunc(writes, func(a, b write) int { return int(a.version) - int(b.version) })
	for _, w := range writes {
		m.written(w.version)
		m.apply(w.key, w.value)
		if w.key == counter {
			incremented++
		}
	}
	require.NotZero(m.t, incremented)
	require.Equal(m.t, before+incremented, m.state[counter].n, "an increment was lost or applied twice")

	if isCompacting {
		m.compacted()
	}
	m.checkAll(m.instance())
}

// increment fails when the counter has changed after it was read
func (m *modelCheck) increment(db *DatabaseTestImpl, counter types.KVGet) (modelValue, *SetResult, error) {
	keys := []types.KVGet{counter}
	kvs, err := db.GetKVs(m.t.Context(), keys)
	if err != nil {
		return modelValue{}, nil, err
	}

	var current struct {
		N int `json:"n"`
	}
	if len(kvs) != 0 {
		if err = sonic.Unmarshal(kvs[0].Value, &current); err != nil {
			return modelValue{}, nil, err
		}
	}

	incremented := modelValue{n: current.N + 1, value: modelJson(current.N+1, 0)}
	res, err := db.TransactKVs(m.t.Context(), checksOfRead(keys, kvs), []types.KVWrite{
		{Keyspace: counter.Keyspace, Key: counter.Key, Value: incremented.value},
	}, nil)
	if err != nil {
		return modelValue{}, nil, err
	}
	return incremented, &SetResult{Version: res.Version}, nil
}

func (m *modelCheck) get() {
	i, keys := m.instance(), m.keys()
	m.logf("get on %d: %v", i, keys)
	m.checkGet(i, keys)
}

func (m *modelCheck) checkGet(i int, keys []types.KVGet) {
	kvs, err := m.dbs[i].GetKVs(m.t.Context(), keys)
	require.NoError(m.t, err)
	m.requireKVs(m.state, keys, kvs)

	found, err := m.dbs[i].ExistKVs(m.t.Context(), keys)
	require.NoError(m.t, err)
	require.Len(m.t, found, len(kvs))
	for _, key := range found {
		require.Equal(m.t, m.state[types.KVGet{Keyspace: key.Keyspace, Key: key.Key}].version, key.Version)
	}
}

func (m *modelCheck) list() {
	i, keyspace := m.instance(), m.keyspace()

	var startKey *string
	if m.rnd.IntN(3) == 0 {
		startKey = new(m.key().Key)
	}
	var minN *int
	if m.rnd.IntN(3) == 0 {
		minN = new(m.rnd.IntN(1000))
	}
	m.logf("list on %d: %s", i, keyspace)
	m.checkList(i, m.state, keyspace, startKey, minN, nil)
}

func (m *modelCheck) checkList(i int, state modelState, keyspace string, startKey *string, minN *int, snapshot *types.SnapshotRead) {
	var opts []ListKVOption
	if startKey != nil {
		opts = append(opts, WithListKVStartKey(*startKey))
	}
	if minN != nil {
		filter, err := jqf.Parse(fmt.Sprintf("n >= %d", *minN))
		require.NoError(m.t, err)
		opts = append(opts, WithListKVValueFilter(*filter))
	}
	if snapshot != nil {
		opts = append(opts, WithListKVSnapshot(*snapshot))
	}

	var expected []types.KVGet
	for key, value := range state {
		if key.Keyspace == keyspace && (startKey == nil || key.Key > *startKey) && (minN == nil || value.n >= *minN) {
			expected = append(expected, key)
		}
	}
	slices.SortFunc(expected, func(a, b types.KVGet) int { return strings.Compare(a.Key, b.Key) })

	var actual []types.KVGet
	for item, err := range m.dbs[i].ListKVs(m.t.Context(), keyspace, opts...) {
		require.NoError(m.t, err)

		key := types.KVGet{Keyspace: keyspace, Key: item.Key}
		actual = append(actual, key)
		m.requireKV(state, *item)
	}
	require.Equal(m.t, expected, actual, "list of %s on %d", keyspace, i)
}

func (m *modelCheck) takeSnapshot() {
	i := m.instance()
	isFreeze := m.rnd.IntN(2) == 0
	m.logf("take snapshot on %d, freeze: %t", i, isFreeze)

	snapshot := modelSnapshot{state: maps.Clone(m.state), owner: i, frozen: isFreeze}

	if isFreeze {
		snapshot.read = newFrozenSnapshot(m.t, m.dbs[i])
	} else {
		read, err := m.dbs[i].NewSnapshot(m.t.Context())
		require.NoError(m.t, err)
		snapshot.read = *read
	}

	m.snapshots = append(m.snapshots, snapshot)
}

// readSnapshot reads from any instance, a freeze also holds back the compactions of the others
func (m *modelCheck) readSnapshot() {
	if len(m.snapshots) == 0 {
		return
	}
	i, keyspace := m.instance(), m.keyspace()
	snapshot := m.snapshots[m.rnd.IntN(len(m.snapshots))]
	m.logf("read snapshot %d on %d: %s, freeze: %t", snapshot.read.Version(), i, keyspace, snapshot.frozen)
	m.checkList(i, snapshot.state, keyspace, nil, nil, &snapshot.read)
}

func (m *modelCheck) dropSnapshot() {
	if len(m.snapshots) == 0 {
		return
	}
	index := m.rnd.IntN(len(m.snapshots))
	snapshot := m.snapshots[index]
	m.logf("drop snapshot %d, freeze: %t", snapshot.read.Version(), snapshot.frozen)

	if snapshot.frozen {
		require.NoError(m.t, m.dbs[snapshot.owner].RemoveSnapshotFreeze(m.t.Context(), snapshot.read))
	}
	m.snapshots = slices.Delete(m.snapshots, index, index+1)
}

func (m *modelCheck) changeSettings() {
	i := m.instance()

	settings, err := m.dbs[i].GetSettings(m.t.Context())
	require.NoError(m.t, err)

	// the opposite of what the next compaction would leave, as setting the same value is an error
	var opt SettingsChangeOption
	if m.rnd.IntN(2) == 0 {
		opt = WithSettingCompression(!nextOrCurrent(settings.NextCompression, settings.Compression))
	} else {
		opt = WithSettingBlockIndex(!nextOrCurrent(settings.NextBlockIndex, settings.BlockIndex))
	}
	m.logf("change settings on %d", i)

	res, err := m.dbs[i].SetSettings(m.t.Context(), opt)
	require.NoError(m.t, err)
	m.written(res.Version)
}

func nextOrCurrent(next *bool, current bool) bool {
	if next != nil {
		return *next
	}
	return current
}

func (m *modelCheck) compactionConfig() maintenance.CompactionConfig {
	cfg := defaultCompactionConfig
	// many small blocks
	if m.rnd.IntN(2) == 0 {
		cfg.BlockSize = 4 * 1024
	}
	return cfg
}

func (m *modelCheck) compact(i int) {
	m.logf("compact on %d", i)

	_, err := m.dbs[i].maintenanceClient.Compact(m.t.Context(), m.compactionConfig())
	require.NoError(m.t, err)
	m.compacted()
}

func (m *modelCheck) compacted() {
	sm := requireSync(m.t, m.dbs[0])
	require.GreaterOrEqual(m.t, sm.Version, m.version)
	m.version = sm.Version

	// a snapshot that is not frozen ends with a compaction
	m.snapshots = slices.DeleteFunc(m.snapshots, func(snapshot modelSnapshot) bool {
		return !snapshot.frozen
	})
}

func (m *modelCheck) garbageCollect() {
	i := m.instance()
	m.logf("garbage collect on %d", i)

	// the wait of the garbage collection is skipped, it gives the other instances the time to sync
	for _, db := range m.dbs {
		requireSync(m.t, db)
	}
	requireGarbageCollect(m.t, m.dbs[i])
}

func (m *modelCheck) reopen() {
	i := m.instance()
	isNew := m.rnd.IntN(2) == 0
	m.logf("reopen %d, without its data: %t", i, isNew)

	if isNew {
		m.dbs[i].OpenNew()
	} else {
		m.dbs[i].Reopen()
	}

	// its freezes are released
	m.snapshots = slices.DeleteFunc(m.snapshots, func(snapshot modelSnapshot) bool {
		return snapshot.frozen && snapshot.owner == i
	})
	m.checkAll(i)
}

// checkAll compares everything the instance has with the model
func (m *modelCheck) checkAll(i int) {
	expected := make(map[string]struct{})
	for key := range m.state {
		expected[key.Keyspace] = struct{}{}
	}

	keyspaces, err := m.dbs[i].ListKeyspaces(m.t.Context())
	require.NoError(m.t, err)

	actual := make(map[string]struct{})
	for _, keyspace := range keyspaces {
		actual[keyspace.Name] = struct{}{}
	}
	require.Equal(m.t, expected, actual, "keyspaces on %d", i)

	for keyspace := range expected {
		m.checkList(i, m.state, keyspace, nil, nil, nil)
	}
	if len(m.state) != 0 {
		m.checkGet(i, slices.Collect(maps.Keys(m.state)))
	}
}

// requireKVs checks that kvs are exactly the keys that exist
func (m *modelCheck) requireKVs(state modelState, keys []types.KVGet, kvs []types.KV) {
	m.t.Helper()

	expected := 0
	for _, key := range keys {
		if _, ok := state[key]; ok {
			expected++
		}
	}
	require.Len(m.t, kvs, expected)
	for _, kv := range kvs {
		m.requireKV(state, kv)
	}
}

func (m *modelCheck) requireKV(state modelState, kv types.KV) {
	m.t.Helper()

	key := types.KVGet{Keyspace: kv.Keyspace, Key: kv.Key}
	expected, ok := state[key]
	require.True(m.t, ok, "%v must not exist", key)
	require.Equal(m.t, expected.version, kv.Version, "version of %v", key)
	require.Equal(m.t, string(expected.value), string(kv.Value), "value of %v", key)

	if !expected.expires {
		require.Nil(m.t, kv.ExpiresAt, "%v must not expire", key)
		return
	}
	require.NotNil(m.t, kv.ExpiresAt, "%v must expire", key)
	require.WithinDuration(m.t, time.Now().Add(24*time.Hour), *kv.ExpiresAt, time.Hour)
}
