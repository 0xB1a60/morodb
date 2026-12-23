package primitive

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFormatBool(t *testing.T) {
	t.Parallel()

	require.Equal(t, "1", FormatBool(true))
	require.Equal(t, "0", FormatBool(false))
}

func TestFormatBool_RoundTripsWithMustBool(t *testing.T) {
	t.Parallel()

	require.True(t, MustBool(FormatBool(true)))
	require.False(t, MustBool(FormatBool(false)))
}
