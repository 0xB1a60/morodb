package types

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/jqf"
)

func TestValidateTransaction(t *testing.T) {
	t.Parallel()

	filter, err := jqf.Parse("n = 1")
	require.NoError(t, err)

	exists := KVCheck{Keyspace: "ks", Key: "a", MustExist: true}
	isNew := KVCheck{Keyspace: "ks", Key: "a", ExpectedVersion: new(uint64(0))}
	write := KVWrite{Keyspace: "ks", Key: "a", Value: JSON(`{}`)}

	checks := func(count int) []KVCheck {
		res := make([]KVCheck, 0, count)
		for i := range count {
			res = append(res, KVCheck{Keyspace: "ks", Key: fmt.Sprint(i), MustExist: true})
		}
		return res
	}

	const oneOf = "exactly one of"
	for _, tc := range []struct {
		name   string
		checks []KVCheck
		writes []KVWrite
		// expected is empty when the transaction is valid
		expected string
	}{
		{"must exist", []KVCheck{exists}, []KVWrite{write}, ""},
		{"new", []KVCheck{isNew}, []KVWrite{write}, ""},
		{"version", []KVCheck{{Keyspace: "ks", Key: "a", ExpectedVersion: new(uint64(5))}}, []KVWrite{write}, ""},
		{"precondition", []KVCheck{{Keyspace: "ks", Key: "a", ExpectedPrecondition: filter}}, []KVWrite{write}, ""},
		{"same key in different keyspaces", []KVCheck{exists, {Keyspace: "other", Key: "a", MustExist: true}}, []KVWrite{write}, ""},
		{"maximum checks", checks(10_240), []KVWrite{write}, ""},

		{"both empty", nil, nil, "at least one check"},
		{"no checks", nil, []KVWrite{write}, "at least one check"},
		{"no writes", []KVCheck{exists}, nil, "at least one write"},
		{"too many checks", checks(10_241), []KVWrite{write}, "at most 10240 checks"},
		{"duplicate check", []KVCheck{exists, isNew}, []KVWrite{write}, "duplicate check detected: ks/a"},
		{"no keyspace", []KVCheck{{Key: "a", MustExist: true}}, []KVWrite{write}, "invalid keyspace"},
		{"no key", []KVCheck{{Keyspace: "ks", MustExist: true}}, []KVWrite{write}, "invalid key"},

		{"no condition", []KVCheck{{Keyspace: "ks", Key: "a"}}, []KVWrite{write}, oneOf},
		{"version and precondition", []KVCheck{{Keyspace: "ks", Key: "a", ExpectedVersion: new(uint64(1)), ExpectedPrecondition: filter}}, []KVWrite{write}, oneOf},
		{"version 0 and must exist", []KVCheck{{Keyspace: "ks", Key: "a", ExpectedVersion: new(uint64(0)), MustExist: true}}, []KVWrite{write}, oneOf},
		{"precondition and must exist", []KVCheck{{Keyspace: "ks", Key: "a", ExpectedPrecondition: filter, MustExist: true}}, []KVWrite{write}, oneOf},
		{"empty precondition", []KVCheck{{Keyspace: "ks", Key: "a", ExpectedPrecondition: &jqf.Filter{}}}, []KVWrite{write}, "must not be empty"},

		{"delete existing", []KVCheck{exists}, []KVWrite{{Keyspace: "ks", Key: "a", IsDeleted: true}}, ""},
		{"delete new", []KVCheck{isNew}, []KVWrite{{Keyspace: "ks", Key: "a", IsDeleted: true}}, "must be greater than zero"},
		{"delete other key", []KVCheck{isNew}, []KVWrite{{Keyspace: "other", Key: "a", IsDeleted: true}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateTransaction(tc.checks, tc.writes)
			if tc.expected == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.expected)
		})
	}
}
