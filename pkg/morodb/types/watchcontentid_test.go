package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWatchFilter_ContentId_Deterministic(t *testing.T) {
	t.Parallel()

	f := WatchKeyspace("orders")

	first := f.ContentId()
	second := f.ContentId()
	require.Equal(t, first, second)
}

func TestWatchFilter_ContentId_EqualFiltersMatch(t *testing.T) {
	t.Parallel()

	a := WatchKeyspace("orders")
	b := WatchKeyspace("orders")

	require.Equal(t, a.ContentId(), b.ContentId())

	x := WatchAll()
	y := WatchAll()
	require.Equal(t, x.ContentId(), y.ContentId())

	k1 := WatchSpecificKeys([]KVGet{{Keyspace: "a", Key: "1"}})
	k2 := WatchSpecificKeys([]KVGet{{Keyspace: "a", Key: "1"}})
	require.Equal(t, k1.ContentId(), k2.ContentId())

	v1 := WatchValue(*mustParseFilter(t, `age > 30`))
	v2 := WatchValue(*mustParseFilter(t, `age > 30`))
	require.Equal(t, v1.ContentId(), v2.ContentId())
}

func TestWatchFilter_ContentId_KeyOrderIndependent(t *testing.T) {
	t.Parallel()

	a := WatchSpecificKeys([]KVGet{
		{Keyspace: "a", Key: "1"},
		{Keyspace: "b", Key: "2"},
		{Keyspace: "a", Key: "3"},
	})
	b := WatchSpecificKeys([]KVGet{
		{Keyspace: "a", Key: "3"},
		{Keyspace: "a", Key: "1"},
		{Keyspace: "b", Key: "2"},
	})

	require.Equal(t, a.ContentId(), b.ContentId())
}

func TestWatchFilter_ContentId_DoesNotMutateKeys(t *testing.T) {
	t.Parallel()

	keys := []KVGet{
		{Keyspace: "b", Key: "2"},
		{Keyspace: "a", Key: "3"},
		{Keyspace: "a", Key: "1"},
	}
	snapshot := append([]KVGet(nil), keys...)

	f := WatchSpecificKeys(keys)
	_ = f.ContentId()

	require.Equal(t, snapshot, keys)
	require.Equal(t, snapshot, f.Keys)
}

func TestWatchFilter_ContentId_DifferentFiltersDiffer(t *testing.T) {
	t.Parallel()

	filters := map[string]WatchFilter{
		"all":            WatchAll(),
		"keyspace a":     WatchKeyspace("a"),
		"keyspace b":     WatchKeyspace("b"),
		"keyspace empty": WatchKeyspace(""),
		"keys a/1":       WatchSpecificKeys([]KVGet{{Keyspace: "a", Key: "1"}}),
		"keys a/2":       WatchSpecificKeys([]KVGet{{Keyspace: "a", Key: "2"}}),
		"keys b/1":       WatchSpecificKeys([]KVGet{{Keyspace: "b", Key: "1"}}),
		"keys a/1,a/2": WatchSpecificKeys([]KVGet{
			{Keyspace: "a", Key: "1"}, {Keyspace: "a", Key: "2"},
		}),
		"value age>30": WatchValue(*mustParseFilter(t, `age > 30`)),
		"value age>31": WatchValue(*mustParseFilter(t, `age > 31`)),
	}

	seen := map[uint64]string{}
	for name, f := range filters {
		id := f.ContentId()
		if other, ok := seen[id]; ok {
			require.Failf(t, "content id collision", "%q and %q share id %d", name, other, id)
		}
		seen[id] = name
	}
}

func TestWatchFilter_ContentId_NilKeyspaceDiffersFromEmptyKeyspace(t *testing.T) {
	t.Parallel()

	all := WatchAll()
	empty := WatchKeyspace("")

	require.NotEqual(t, all.ContentId(), empty.ContentId())
}

func TestWatchFilter_ContentId_LengthPrefixingPreventsAmbiguity(t *testing.T) {
	t.Parallel()

	a := WatchSpecificKeys([]KVGet{{Keyspace: "ab", Key: "c"}})
	b := WatchSpecificKeys([]KVGet{{Keyspace: "a", Key: "bc"}})

	require.NotEqual(t, a.ContentId(), b.ContentId())
}

func TestWatchFilter_ContentId_KeyspaceVsKeyNotInterchangeable(t *testing.T) {
	t.Parallel()

	a := WatchSpecificKeys([]KVGet{{Keyspace: "x", Key: "y"}})
	b := WatchSpecificKeys([]KVGet{{Keyspace: "y", Key: "x"}})

	require.NotEqual(t, a.ContentId(), b.ContentId())
}

func TestWatchFilter_ContentId_ValueFilterUsesRawExpression(t *testing.T) {
	t.Parallel()

	a := WatchValue(*mustParseFilter(t, `age > 30`))
	b := WatchValue(*mustParseFilter(t, `age   >   30`))

	require.NotEqual(t, a.ContentId(), b.ContentId())
}

func TestWatchFilter_ContentId_LargeFilter(t *testing.T) {
	t.Parallel()

	keys := make([]KVGet, 0, 2_000)
	for i := range 2_000 {
		keys = append(keys, KVGet{Keyspace: "ks", Key: "key-" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('a'+(i/676)%26))})
	}

	// reversed copy must yield the same id even when the scratch buffer spills to the heap
	reversed := make([]KVGet, len(keys))
	for i, k := range keys {
		reversed[len(keys)-1-i] = k
	}

	a := WatchSpecificKeys(keys)
	b := WatchSpecificKeys(reversed)

	require.Equal(t, a.ContentId(), b.ContentId())
}

func TestWatchFilter_ContentId_EmptyKeysSliceEqualsNilKeys(t *testing.T) {
	t.Parallel()

	a := WatchFilter{Keys: nil}
	b := WatchFilter{Keys: []KVGet{}}

	require.Equal(t, a.ContentId(), b.ContentId())
}

func TestWatchFilter_ContentId_ConcurrentUse(t *testing.T) {
	t.Parallel()

	f := WatchSpecificKeys([]KVGet{{Keyspace: "b", Key: "2"}, {Keyspace: "a", Key: "1"}})
	want := f.ContentId()

	done := make(chan uint64, 16)
	for range 16 {
		go func() { done <- f.ContentId() }()
	}
	for range 16 {
		require.Equal(t, want, <-done)
	}
}
