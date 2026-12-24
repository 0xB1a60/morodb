package types

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/jqf"
)

func mustParseFilter(t *testing.T, expr string) *jqf.Filter {
	t.Helper()

	f, err := jqf.Parse(expr)
	require.NoError(t, err)
	require.NotNil(t, f)
	return f
}

func TestWatchAll(t *testing.T) {
	t.Parallel()

	f := WatchAll()

	require.Nil(t, f.Keyspace)
	require.Empty(t, f.Keys)
	require.Nil(t, f.ValueFilter)
	require.NoError(t, f.Validate())
}

func TestWatchKeyspace(t *testing.T) {
	t.Parallel()

	f := WatchKeyspace("orders")

	require.NotNil(t, f.Keyspace)
	require.Equal(t, "orders", *f.Keyspace)
	require.Empty(t, f.Keys)
	require.Nil(t, f.ValueFilter)
	require.NoError(t, f.Validate())
}

func TestWatchKeyspace_DoesNotAliasArgument(t *testing.T) {
	t.Parallel()

	a := WatchKeyspace("a")
	b := WatchKeyspace("b")

	require.Equal(t, "a", *a.Keyspace)
	require.Equal(t, "b", *b.Keyspace)
	require.NotSame(t, a.Keyspace, b.Keyspace)
}

func TestWatchSpecificKeys(t *testing.T) {
	t.Parallel()

	keys := []KVGet{
		{Keyspace: "ks", Key: "k1"},
		{Keyspace: "ks", Key: "k2"},
	}

	f := WatchSpecificKeys(keys)

	require.Nil(t, f.Keyspace)
	require.Equal(t, keys, f.Keys)
	require.Nil(t, f.ValueFilter)
	require.NoError(t, f.Validate())
}

func TestWatchValue(t *testing.T) {
	t.Parallel()

	parsed := mustParseFilter(t, `age > 30`)

	f := WatchValue(*parsed)

	require.Nil(t, f.Keyspace)
	require.Empty(t, f.Keys)
	require.NotNil(t, f.ValueFilter)
	require.Equal(t, parsed.Raw, f.ValueFilter.Raw)
	require.NoError(t, f.Validate())
}

func TestWatchValue_StoresCopyOfFilter(t *testing.T) {
	t.Parallel()

	parsed := mustParseFilter(t, `age > 30`)

	f := WatchValue(*parsed)
	parsed.Raw = "mutated"

	require.Equal(t, `age > 30`, f.ValueFilter.Raw)
}

func TestWatchFilter_Validate(t *testing.T) {
	t.Parallel()

	valueFilter := mustParseFilter(t, `age > 30`)
	validKeyspace := "ks"
	emptyKeyspace := ""
	longKeyspace := strings.Repeat("a", 1_025)

	tests := []struct {
		name    string
		filter  WatchFilter
		wantErr string
	}{
		{
			name:   "zero value watches everything",
			filter: WatchFilter{},
		},
		{
			name:   "keyspace only",
			filter: WatchFilter{Keyspace: &validKeyspace},
		},
		{
			name:    "empty keyspace",
			filter:  WatchFilter{Keyspace: &emptyKeyspace},
			wantErr: "invalid keyspace",
		},
		{
			name:    "keyspace too long",
			filter:  WatchFilter{Keyspace: &longKeyspace},
			wantErr: "invalid keyspace length",
		},
		{
			name: "keyspace together with keys",
			filter: WatchFilter{
				Keyspace: &validKeyspace,
				Keys:     []KVGet{{Keyspace: "ks", Key: "k"}},
			},
			wantErr: "keys must not be specified",
		},
		{
			name: "valid keys",
			filter: WatchFilter{
				Keys: []KVGet{{Keyspace: "ks", Key: "k1"}, {Keyspace: "ks", Key: "k2"}},
			},
		},
		{
			name: "keys with empty key",
			filter: WatchFilter{
				Keys: []KVGet{{Keyspace: "ks", Key: ""}},
			},
			wantErr: "invalid key",
		},
		{
			name: "keys with empty keyspace",
			filter: WatchFilter{
				Keys: []KVGet{{Keyspace: "", Key: "k"}},
			},
			wantErr: "invalid keyspace",
		},
		{
			name: "duplicate keys",
			filter: WatchFilter{
				Keys: []KVGet{{Keyspace: "ks", Key: "k"}, {Keyspace: "ks", Key: "k"}},
			},
			wantErr: "duplicate key",
		},
		{
			name: "keys together with value filter",
			filter: WatchFilter{
				Keys:        []KVGet{{Keyspace: "ks", Key: "k"}},
				ValueFilter: valueFilter,
			},
			wantErr: "value filter must not be specified",
		},
		{
			name:   "value filter only",
			filter: WatchFilter{ValueFilter: valueFilter},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.filter.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestWatchFilter_Validate_KeyspaceWithValueFilterIsAccepted(t *testing.T) {
	t.Parallel()

	ks := "ks"
	f := WatchFilter{
		Keyspace:    &ks,
		ValueFilter: mustParseFilter(t, `age > 30`),
	}

	require.NoError(t, f.Validate())
}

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
