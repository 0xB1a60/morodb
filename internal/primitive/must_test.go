package primitive

import (
	"math"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMustUint64(t *testing.T) {
	t.Parallel()

	tests := map[string]uint64{
		"0":                    0,
		"1":                    1,
		"007":                  7,
		"18446744073709551615": math.MaxUint64,
		"9223372036854775808":  1 << 63,
	}

	for in, want := range tests {
		t.Run(in, func(t *testing.T) {
			require.Equal(t, want, MustUint64(in))
		})
	}
}

func TestMustUint64_PanicsOnInvalidInput(t *testing.T) {
	t.Parallel()

	for _, in := range []string{"", "-1", "+1", "1.5", "abc", " 1", "1 ", "0x10", "18446744073709551616", "1e3"} {
		t.Run(in, func(t *testing.T) {
			require.Panics(t, func() { MustUint64(in) })
		})
	}
}

func TestMustUint64_RoundTripsWithFormatUint(t *testing.T) {
	t.Parallel()

	for _, v := range []uint64{0, 1, 42, math.MaxUint32, math.MaxInt64, math.MaxUint64} {
		require.Equal(t, v, MustUint64(strconv.FormatUint(v, 10)))
	}
}

func TestMustBool(t *testing.T) {
	t.Parallel()

	truthy := []string{"1", "t", "T", "TRUE", "true", "True"}
	falsy := []string{"0", "f", "F", "FALSE", "false", "False"}

	for _, in := range truthy {
		require.True(t, MustBool(in), in)
	}
	for _, in := range falsy {
		require.False(t, MustBool(in), in)
	}
}

func TestMustBool_PanicsOnInvalidInput(t *testing.T) {
	t.Parallel()

	for _, in := range []string{"", "yes", "no", "2", "-1", "tRUE", " true", "true ", "on"} {
		t.Run(in, func(t *testing.T) {
			require.Panics(t, func() { MustBool(in) })
		})
	}
}
