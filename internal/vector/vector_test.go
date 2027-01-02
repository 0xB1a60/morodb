package vector

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	t.Parallel()

	for text, want := range map[string]float32{"0.5": 0.5, "-1.2e-05": -1.2e-05, "3": 3, "1e-60": 0, "0.1": 0.1} {
		got, err := Parse(text)
		require.NoError(t, err)
		require.InDelta(t, want, got, 0)
	}

	_, err := Parse("1e39")
	require.EqualError(t, err, "the number 1e39 is too large for a float32")
}

func TestEncode(t *testing.T) {
	t.Parallel()

	encoded := Encode([]float32{1, -2})
	require.Equal(t, []byte{0, 0, 0x80, 0x3f, 0, 0, 0, 0xc0}, encoded)
	require.Equal(t, 2, Dimensions(encoded))
}

func TestHasOnlyZeros(t *testing.T) {
	t.Parallel()

	require.True(t, HasOnlyZeros(Encode([]float32{0, float32(math.Copysign(0, -1))})))
	require.False(t, HasOnlyZeros(Encode([]float32{0, 1e-30})))
}
