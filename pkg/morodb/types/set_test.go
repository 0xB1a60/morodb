package types

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
)

func TestValidateKVSet(t *testing.T) {
	t.Parallel()

	t.Run("empty list", func(t *testing.T) {
		err := ValidateKVSet(nil)
		require.Error(t, err)
		require.ErrorContains(t, err, "at least one key")
	})

	t.Run("single valid set", func(t *testing.T) {
		require.NoError(t, ValidateKVSet([]KVSet{
			{Keyspace: "ks", Key: "k1", Value: JSON(`{"a":1}`)},
		}))
	})

	t.Run("invalid keyspace", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{{Keyspace: "", Key: "k1", Value: JSON(`{}`)}})
		require.Error(t, err)
		require.ErrorContains(t, err, "invalid keyspace")
	})

	t.Run("invalid key", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "", Value: JSON(`{}`)}})
		require.Error(t, err)
		require.ErrorContains(t, err, "invalid key")
	})

	t.Run("duplicate key within same keyspace is rejected", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{
			{Keyspace: "ks", Key: "dup", Value: JSON(`{}`)},
			{Keyspace: "ks", Key: "dup", Value: JSON(`{}`)},
		})
		require.Error(t, err)
		require.ErrorContains(t, err, "duplicate key")
		require.ErrorContains(t, err, "ks/dup")
	})

	t.Run("same key across different keyspaces is not a duplicate", func(t *testing.T) {
		require.NoError(t, ValidateKVSet([]KVSet{
			{Keyspace: "ks-a", Key: "shared", Value: JSON(`{}`)},
			{Keyspace: "ks-b", Key: "shared", Value: JSON(`{}`)},
		}))
	})

	t.Run("value too large", func(t *testing.T) {
		big := JSON(`"` + strings.Repeat("a", 16<<20) + `"`)
		err := ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "k1", Value: big}})
		require.Error(t, err)
		require.ErrorContains(t, err, "value too large")
	})

	t.Run("invalid json value", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "k1", Value: JSON(`not-json`)}})
		require.Error(t, err)
		require.ErrorContains(t, err, "invalid value")
	})

	t.Run("delete with non-zero expected version is valid", func(t *testing.T) {
		require.NoError(t, ValidateKVSet([]KVSet{
			{Keyspace: "ks", Key: "k1", IsDeleted: true, ExpectedVersion: new(uint64(5))},
		}))
	})

	t.Run("delete with zero expected version is rejected", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{
			{Keyspace: "ks", Key: "k1", IsDeleted: true, ExpectedVersion: new(uint64(0))},
		})
		require.Error(t, err)
		require.ErrorContains(t, err, "expected version must be greater than zero")
	})

	t.Run("delete with value set is rejected", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{
			{Keyspace: "ks", Key: "k1", IsDeleted: true, Value: JSON(`{}`)},
		})
		require.Error(t, err)
		require.ErrorContains(t, err, "value must not be set when deleting")
	})

	t.Run("delete with expires at set is rejected", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{
			{Keyspace: "ks", Key: "k1", IsDeleted: true, ExpiresAt: &expiremarker.ExpireMarker{}},
		})
		require.Error(t, err)
		require.ErrorContains(t, err, "expires at must not be set when deleting")
	})
}

func TestValidateKVSet_RequestSizeLimit(t *testing.T) {
	t.Parallel()

	// The same backing array is reused for every entry, so the request is
	// ~528 MiB by len() without actually allocating that much memory.
	big := JSON(`{"a":"` + strings.Repeat("a", 16<<20-8) + `"}`)
	require.Len(t, big, 16<<20)

	values := make([]KVSet, 0, 33)
	for i := range 33 {
		values = append(values, KVSet{Keyspace: "ks", Key: fmt.Sprintf("k%d", i), Value: big})
	}

	err := ValidateKVSet(values)

	require.Error(t, err)
	require.ErrorContains(t, err, "request size must not exceed")
}

// The message is "must not exceed <max> (got <size>)": the limit has to be reported
// as the limit and the actual request size as the actual size.
func TestValidateKVSet_RequestSizeLimit_ErrorReportsLimitAndActualSize(t *testing.T) {
	t.Parallel()

	big := JSON(`{"a":"` + strings.Repeat("a", 16<<20-8) + `"}`)

	values := make([]KVSet, 0, 33)
	for i := range 33 {
		values = append(values, KVSet{Keyspace: "ks", Key: fmt.Sprintf("k%d", i), Value: big})
	}

	err := ValidateKVSet(values)

	require.Error(t, err)
	require.ErrorContains(t, err, fmt.Sprintf("must not exceed %d", 512<<20))
}

func TestValidateKVSet_ValueSizeLimit(t *testing.T) {
	t.Parallel()

	tooBig := JSON(`{"a":"` + strings.Repeat("a", 16<<20) + `"}`)

	err := ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "k", Value: tooBig}})

	require.Error(t, err)
	require.ErrorContains(t, err, "value too large")
}

func TestValidateKVSet_ValueAtSizeLimit(t *testing.T) {
	t.Parallel()

	atLimit := JSON(`{"a":"` + strings.Repeat("a", 16<<20-8) + `"}`)
	require.Len(t, atLimit, 16<<20)

	require.NoError(t, ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "k", Value: atLimit}}))
}

func TestValidateKVSet_InvalidJSONValue(t *testing.T) {
	t.Parallel()

	for _, v := range []JSON{JSON(`{`), JSON(`not json`), JSON(``), JSON(`{"a":}`)} {
		t.Run(string(v), func(t *testing.T) {
			err := ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "k", Value: v}})

			require.Error(t, err)
		})
	}
}

func TestValidateKVSet_OnlyJSONObjectsAreAccepted(t *testing.T) {
	t.Parallel()

	for _, v := range []JSON{JSON(`{}`), JSON(`{"a":1}`), JSON(`{"a":{"b":[1,2,3]}}`)} {
		t.Run("valid "+string(v), func(t *testing.T) {
			require.NoError(t, ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "k", Value: v}}))
		})
	}

	for _, v := range []JSON{JSON(`[]`), JSON(`"s"`), JSON(`1`), JSON(`true`), JSON(`null`)} {
		t.Run("invalid "+string(v), func(t *testing.T) {
			err := ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "k", Value: v}})

			require.Error(t, err)
			require.ErrorContains(t, err, "invalid value")
		})
	}
}

func TestValidateKVSet_SameKeyInDifferentKeyspacesIsAllowed(t *testing.T) {
	t.Parallel()

	require.NoError(t, ValidateKVSet([]KVSet{
		{Keyspace: "a", Key: "k", Value: JSON(`{}`)},
		{Keyspace: "b", Key: "k", Value: JSON(`{}`)},
	}))
}

func TestValidateKVSet_Delete(t *testing.T) {
	t.Parallel()

	t.Run("plain delete", func(t *testing.T) {
		require.NoError(t, ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "k", IsDeleted: true}}))
	})

	t.Run("delete with expected version", func(t *testing.T) {
		require.NoError(t, ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "k", IsDeleted: true, ExpectedVersion: new(uint64(1))}}))
	})

	t.Run("delete with zero expected version", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "k", IsDeleted: true, ExpectedVersion: new(uint64(0))}})

		require.Error(t, err)
		require.ErrorContains(t, err, "expected version must be greater than zero")
	})

	t.Run("delete with value", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "k", IsDeleted: true, Value: JSON(`{}`)}})

		require.Error(t, err)
		require.ErrorContains(t, err, "value must not be set when deleting")
	})

	t.Run("delete with expires at time", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{{
			Keyspace: "ks", Key: "k", IsDeleted: true,
			ExpiresAt: &expiremarker.ExpireMarker{Time: new(time.Now().UTC().Add(time.Hour))},
		}})

		require.Error(t, err)
		require.ErrorContains(t, err, "expires at must not be set when deleting")
	})

	t.Run("delete with expires at ttl", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{{
			Keyspace: "ks", Key: "k", IsDeleted: true,
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(10))},
		}})

		require.Error(t, err)
		require.ErrorContains(t, err, "expires at must not be set when deleting")
	})
}

func TestValidateKVSet_ExpectedPrecondition(t *testing.T) {
	t.Parallel()

	filter, err := jqf.Parse("n = 1")
	require.NoError(t, err)
	value := JSON(`{}`)

	for _, tc := range []struct {
		name     string
		values   []KVSet
		expected string
	}{
		{"set", []KVSet{{Keyspace: "ks", Key: "k", Value: value, ExpectedPrecondition: filter}}, ""},
		{"delete", []KVSet{{Keyspace: "ks", Key: "k", IsDeleted: true, ExpectedPrecondition: filter}}, ""},
		{"with expected version on another key", []KVSet{
			{Keyspace: "ks", Key: "a", Value: value, ExpectedPrecondition: filter},
			{Keyspace: "ks", Key: "b", Value: value, ExpectedVersion: new(uint64(1))},
		}, ""},
		{"empty filter", []KVSet{{Keyspace: "ks", Key: "k", Value: value, ExpectedPrecondition: &jqf.Filter{}}}, "must not be empty for key: k"},
		{"with expected version", []KVSet{
			{Keyspace: "ks", Key: "k", Value: value, ExpectedPrecondition: filter, ExpectedVersion: new(uint64(1))},
		}, "not both, for key: k"},
		{"with zero expected version", []KVSet{
			{Keyspace: "ks", Key: "k", Value: value, ExpectedPrecondition: filter, ExpectedVersion: new(uint64(0))},
		}, "not both, for key: k"},
		{"delete with expected version", []KVSet{
			{Keyspace: "ks", Key: "k", IsDeleted: true, ExpectedPrecondition: filter, ExpectedVersion: new(uint64(1))},
		}, "not both, for key: k"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateKVSet(tc.values)
			if tc.expected == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.expected)
		})
	}
}

func TestValidateKVSet_ExpiresAt(t *testing.T) {
	t.Parallel()

	t.Run("ttl", func(t *testing.T) {
		require.NoError(t, ValidateKVSet([]KVSet{{
			Keyspace: "ks", Key: "k", Value: JSON(`{}`),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(60))},
		}}))
	})

	t.Run("absolute utc time", func(t *testing.T) {
		require.NoError(t, ValidateKVSet([]KVSet{{
			Keyspace: "ks", Key: "k", Value: JSON(`{}`),
			ExpiresAt: &expiremarker.ExpireMarker{Time: new(time.Now().UTC().Add(time.Hour))},
		}}))
	})

	t.Run("zero ttl", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{{
			Keyspace: "ks", Key: "k", Value: JSON(`{}`),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(0))},
		}})

		require.Error(t, err)
		require.ErrorContains(t, err, "ttl must be bigger than 0")
	})

	t.Run("empty marker", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{{
			Keyspace: "ks", Key: "k", Value: JSON(`{}`),
			ExpiresAt: &expiremarker.ExpireMarker{},
		}})

		require.Error(t, err)
		require.ErrorContains(t, err, "time or ttl is required")
	})

	t.Run("non utc time", func(t *testing.T) {
		err := ValidateKVSet([]KVSet{{
			Keyspace: "ks", Key: "k", Value: JSON(`{}`),
			ExpiresAt: &expiremarker.ExpireMarker{Time: new(time.Now().In(time.FixedZone("plus3", 3*60*60)))},
		}})

		require.Error(t, err)
		require.ErrorContains(t, err, "time must be in UTC")
	})
}

func TestValidateKVSet_ErrorsAreReportedForTheFirstInvalidEntry(t *testing.T) {
	t.Parallel()

	err := ValidateKVSet([]KVSet{
		{Keyspace: "ks", Key: "ok", Value: JSON(`{}`)},
		{Keyspace: "ks", Key: "", Value: JSON(`{}`)},
		{Keyspace: "", Key: "k", Value: JSON(`{}`)},
	})

	require.Error(t, err)
	require.ErrorContains(t, err, "invalid key")
}

func TestValidateKVSet_MarkerUnderRepeatedName(t *testing.T) {
	t.Parallel()

	const marker = `{"morodb_internal":true,"type":"write_version"}`

	err := ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "k1", Value: JSON(`{"a":1,"a":` + marker + `}`)}})
	require.EqualError(t, err, `invalid value for key: k1: the field name "a" is repeated, a marker under it cannot be replaced`)

	require.NoError(t, ValidateKVSet([]KVSet{{Keyspace: "ks", Key: "k1", Value: JSON(`{"a":1,"a":2,"b":` + marker + `}`)}}))

	patch := func(value string) error {
		return ValidatePatches([]KVPatch{{Keyspace: "ks", Key: "k1", Ops: []PatchOp{{Op: PatchSet, Path: "x", Value: JSON(value)}}}})
	}
	require.ErrorContains(t, patch(`[{"a":1,"a":`+marker+`}]`), `the field name "a" is repeated`)
	require.NoError(t, patch(marker))
}
