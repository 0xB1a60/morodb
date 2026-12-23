package types

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateKeys(t *testing.T) {
	t.Parallel()

	t.Run("empty list", func(t *testing.T) {
		err := ValidateKeys(nil)
		require.Error(t, err)
		require.ErrorContains(t, err, "at least 1 key")
	})

	t.Run("single valid key", func(t *testing.T) {
		require.NoError(t, ValidateKeys([]KVGet{
			{Keyspace: "ks", Key: "k1"},
		}))
	})

	t.Run("multiple distinct keys", func(t *testing.T) {
		require.NoError(t, ValidateKeys([]KVGet{
			{Keyspace: "ks", Key: "k1"},
			{Keyspace: "ks", Key: "k2"},
			{Keyspace: "other-ks", Key: "k1"}, // same key, different keyspace: fine
		}))
	})

	t.Run("too many keys", func(t *testing.T) {
		values := make([]KVGet, 10_241)
		for i := range values {
			values[i] = KVGet{Keyspace: "ks", Key: "k-" + strconv.Itoa(i)}
		}
		err := ValidateKeys(values)
		require.Error(t, err)
		require.ErrorContains(t, err, "at most 1024")
	})

	t.Run("invalid keyspace", func(t *testing.T) {
		err := ValidateKeys([]KVGet{{Keyspace: "", Key: "k1"}})
		require.Error(t, err)
		require.ErrorContains(t, err, "invalid keyspace")
	})

	t.Run("invalid key", func(t *testing.T) {
		err := ValidateKeys([]KVGet{{Keyspace: "ks", Key: ""}})
		require.Error(t, err)
		require.ErrorContains(t, err, "invalid key")
	})

	t.Run("duplicate key within same keyspace is rejected", func(t *testing.T) {
		err := ValidateKeys([]KVGet{
			{Keyspace: "ks", Key: "dup"},
			{Keyspace: "ks", Key: "dup"},
		})
		require.Error(t, err)
		require.ErrorContains(t, err, "duplicate key")
		require.ErrorContains(t, err, "ks/dup")
	})

	t.Run("same key across different keyspaces is not a duplicate", func(t *testing.T) {
		require.NoError(t, ValidateKeys([]KVGet{
			{Keyspace: "ks-a", Key: "shared"},
			{Keyspace: "ks-b", Key: "shared"},
		}))
	})
}
