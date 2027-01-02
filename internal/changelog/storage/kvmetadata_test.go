package storage

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/jqf"
)

func TestKVMetadata_RoundTrip(t *testing.T) {
	t.Parallel()

	want := KVMetadata{WriteTimestampPaths: [][]jqf.PathSegment{
		{{Key: "a.b"}},
		// an empty name and the first index are not the same
		{{Key: ""}, {Index: new(0)}, {Index: new(12)}, {Key: "0"}},
	}}

	raw, err := want.Encode()
	require.NoError(t, err)

	got, err := DecodeKVMetadata(raw)
	require.NoError(t, err)
	require.Equal(t, want, got)

	_, err = DecodeKVMetadata([]byte("x"))
	require.Error(t, err)
}
