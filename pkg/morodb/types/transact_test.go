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
	patch := KVPatchWrite{Keyspace: "ks", Key: "a", Ops: []PatchOp{{Op: PatchRemove, Path: "a"}}}

	checks := func(count int) []KVCheck {
		res := make([]KVCheck, 0, count)
		for i := range count {
			res = append(res, KVCheck{Keyspace: "ks", Key: fmt.Sprint(i), MustExist: true})
		}
		return res
	}

	const oneOf = "exactly one of"
	for _, tc := range []struct {
		name    string
		checks  []KVCheck
		writes  []KVWrite
		patches []KVPatchWrite
		// expected is empty when the transaction is valid
		expected string
	}{
		{"must exist", []KVCheck{exists}, []KVWrite{write}, nil, ""},
		{"new", []KVCheck{isNew}, []KVWrite{write}, nil, ""},
		{"version", []KVCheck{{Keyspace: "ks", Key: "a", ExpectedVersion: new(uint64(5))}}, []KVWrite{write}, nil, ""},
		{"precondition", []KVCheck{{Keyspace: "ks", Key: "a", ExpectedPrecondition: filter}}, []KVWrite{write}, nil, ""},
		{"same key in different keyspaces", []KVCheck{exists, {Keyspace: "other", Key: "a", MustExist: true}}, []KVWrite{write}, nil, ""},
		{"maximum checks", checks(10_240), []KVWrite{write}, nil, ""},

		{"both empty", nil, nil, nil, "at least one check"},
		{"no checks", nil, []KVWrite{write}, nil, "at least one check"},
		{"no writes", []KVCheck{exists}, nil, nil, "at least one write or patch"},
		{"only patches", []KVCheck{exists}, nil, []KVPatchWrite{patch}, ""},
		{"writes and patches", []KVCheck{exists}, []KVWrite{write}, []KVPatchWrite{{Keyspace: "ks", Key: "b", Ops: patch.Ops}}, ""},
		{"written and patched", []KVCheck{exists}, []KVWrite{write}, []KVPatchWrite{patch}, "either written or patched, not both: ks/a"},
		{"duplicate patch", []KVCheck{exists}, nil, []KVPatchWrite{patch, patch}, "duplicate key: ks/a"},
		{"patch without operations", []KVCheck{exists}, nil, []KVPatchWrite{{Keyspace: "ks", Key: "a"}}, "at least one operation"},
		{"too many checks", checks(10_241), []KVWrite{write}, nil, "at most 10240 checks"},
		{"duplicate check", []KVCheck{exists, isNew}, []KVWrite{write}, nil, "duplicate check detected: ks/a"},
		{"no keyspace", []KVCheck{{Key: "a", MustExist: true}}, []KVWrite{write}, nil, "invalid keyspace"},
		{"no key", []KVCheck{{Keyspace: "ks", MustExist: true}}, []KVWrite{write}, nil, "invalid key"},

		{"no condition", []KVCheck{{Keyspace: "ks", Key: "a"}}, []KVWrite{write}, nil, oneOf},
		{"version and precondition", []KVCheck{{Keyspace: "ks", Key: "a", ExpectedVersion: new(uint64(1)), ExpectedPrecondition: filter}}, []KVWrite{write}, nil, oneOf},
		{"version 0 and must exist", []KVCheck{{Keyspace: "ks", Key: "a", ExpectedVersion: new(uint64(0)), MustExist: true}}, []KVWrite{write}, nil, oneOf},
		{"precondition and must exist", []KVCheck{{Keyspace: "ks", Key: "a", ExpectedPrecondition: filter, MustExist: true}}, []KVWrite{write}, nil, oneOf},
		{"empty precondition", []KVCheck{{Keyspace: "ks", Key: "a", ExpectedPrecondition: &jqf.Filter{}}}, []KVWrite{write}, nil, "must not be empty"},

		{"delete existing", []KVCheck{exists}, []KVWrite{{Keyspace: "ks", Key: "a", IsDeleted: true}}, nil, ""},
		{"delete new", []KVCheck{isNew}, []KVWrite{{Keyspace: "ks", Key: "a", IsDeleted: true}}, nil, "must be greater than zero"},
		{"delete other key", []KVCheck{isNew}, []KVWrite{{Keyspace: "other", Key: "a", IsDeleted: true}}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateTransaction(tc.checks, tc.writes, tc.patches)
			if tc.expected == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.expected)
		})
	}
}
