package compression

import (
	"bytes"
	"testing"

	"github.com/minio/minlz"
	"github.com/stretchr/testify/require"
)

func TestCalculateType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		size int
		want Type
	}{
		{"empty", 0, None},
		{"one byte", 1, None},
		{"just below threshold", 1_023, None},
		{"threshold", 1_024, MinLZ},
		{"above threshold", 1_025, MinLZ},
		{"one megabyte", 1 << 20, MinLZ},
		{"max block size", minlz.MaxBlockSize, MinLZ},
		{"max block size plus one", minlz.MaxBlockSize + 1, S2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, CalculateType(make([]byte, tt.size)))
		})
	}
}

func TestCalculateType_NilInput(t *testing.T) {
	t.Parallel()

	require.Equal(t, None, CalculateType(nil))
}

func TestCalculateType_DependsOnlyOnLength(t *testing.T) {
	t.Parallel()

	require.Equal(t, CalculateType(make([]byte, 5_000)), CalculateType(randomBytes(t, 5_000)))
}

func TestCalculateType_FeedsCompress(t *testing.T) {
	t.Parallel()

	for _, size := range []int{1_024, 70_000, 2 << 20} {
		input := compressible(size)
		typ := CalculateType(input)
		require.NotEqual(t, None, typ)

		compressed, err := Compress(input, typ)
		require.NoError(t, err)

		decompressed, err := Decompress(bytes.Clone(compressed.B), typ)
		require.NoError(t, err)
		require.True(t, bytes.Equal(input, decompressed.B))
	}
}
