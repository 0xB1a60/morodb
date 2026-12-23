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
