package types

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateKeyspace(t *testing.T) {
	t.Parallel()

	t.Run("valid", func(t *testing.T) {
		require.NoError(t, ValidateKeyspace("my-keyspace"))
	})

	t.Run("empty", func(t *testing.T) {
		err := ValidateKeyspace("")
		require.Error(t, err)
		require.ErrorContains(t, err, "must not be empty")
	})

	t.Run("at max length", func(t *testing.T) {
		require.NoError(t, ValidateKeyspace(strings.Repeat("a", 1_024)))
	})

	t.Run("too long", func(t *testing.T) {
		err := ValidateKeyspace(strings.Repeat("a", 1_025))
		require.Error(t, err)
		require.ErrorContains(t, err, "invalid keyspace length")
	})
}

func TestValidateKey(t *testing.T) {
	t.Parallel()

	t.Run("valid", func(t *testing.T) {
		require.NoError(t, ValidateKey("my-key"))
	})

	t.Run("empty", func(t *testing.T) {
		err := ValidateKey("")
		require.Error(t, err)
		require.ErrorContains(t, err, "must not be empty")
	})

	t.Run("at max length", func(t *testing.T) {
		require.NoError(t, ValidateKey(strings.Repeat("a", 10_240)))
	})

	t.Run("too long", func(t *testing.T) {
		err := ValidateKey(strings.Repeat("a", 10_241))
		require.Error(t, err)
		require.ErrorContains(t, err, "invalid key length")
	})
}
