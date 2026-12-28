package types

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/jqf"
)

func TestValidatePatches(t *testing.T) {
	t.Parallel()

	filter, err := jqf.Parse("n = 1")
	require.NoError(t, err)

	set := func(value string) PatchOp { return PatchOp{Op: PatchSet, Path: "a", Value: JSON(value)} }
	increment := func(value string) PatchOp { return PatchOp{Op: PatchIncrement, Path: "a", Value: JSON(value)} }
	one := func(ops ...PatchOp) []KVPatch { return []KVPatch{{Keyspace: "ks", Key: "a", Ops: ops}} }
	with := func(change func(patch *KVPatch)) []KVPatch {
		patches := one(set(`1`))
		change(&patches[0])
		return patches
	}
	many := func(count int) []KVPatch {
		patches := make([]KVPatch, 0, count)
		for i := range count {
			patches = append(patches, KVPatch{Keyspace: "ks", Key: fmt.Sprint(i), Ops: []PatchOp{set(`1`)}})
		}
		return patches
	}

	for _, tc := range []struct {
		name    string
		patches []KVPatch
		// expected is empty when the patches are valid
		expected string
	}{
		{"set", one(set(`"x"`)), ""},
		{"set null", one(set(`null`)), ""},
		{"set with spaces", one(set(" [1] \n")), ""},
		{"remove", one(PatchOp{Op: PatchRemove, Path: "a"}), ""},
		{"remove ignores the value", one(PatchOp{Op: PatchRemove, Path: "a", Value: JSON(`{`)}), ""},
		{"increment", one(increment(`-1.5`)), ""},
		{"increment with spaces", one(increment(" 1 ")), ""},
		{"version", with(func(patch *KVPatch) { patch.ExpectedVersion = new(uint64(0)) }), ""},
		{"precondition", with(func(patch *KVPatch) { patch.ExpectedPrecondition = filter }), ""},
		{"maximum operations", one(slices.Repeat([]PatchOp{set(`1`)}, 1024)...), ""},
		{"maximum keys", many(10_240), ""},

		{"no patches", nil, "at least one patch"},
		{"no operations", one(), "at least one operation"},
		{"too many operations", one(slices.Repeat([]PatchOp{set(`1`)}, 1025)...), "at most 1024 operations"},
		{"too many keys", many(10_241), "at most 10240 keys"},
		{"duplicate key", slices.Repeat(one(set(`1`)), 2), "duplicate key: ks/a"},
		{"no keyspace", with(func(patch *KVPatch) { patch.Keyspace = "" }), "invalid keyspace"},
		{"no key", with(func(patch *KVPatch) { patch.Key = "" }), "invalid key"},
		{"no op", one(PatchOp{Path: "a", Value: JSON(`1`)}), "op must be specified"},
		{"unknown op", one(PatchOp{Op: "append", Path: "a", Value: JSON(`1`)}), `unknown op: "append"`},
		{"set without a value", one(set(``)), "value must be specified"},
		{"increment without a value", one(increment(``)), "value must be specified"},
		{"malformed value", one(set(`Alice`)), "invalid value"},
		{"value is not UTF-8", one(set("\"\xff\"")), "invalid value"},
		{"value too large", one(set(`"` + strings.Repeat("x", 16<<20) + `"`)), "value too large"},
		{"increment by a string", one(increment(`"1"`)), "must be a number"},
		{"increment by null", one(increment(`null`)), "must be a number"},
		{"increment outside int64", one(increment(`9223372036854775808`)), "int64 range"},
		{"increment too large", one(increment(`1e400`)), "too large"},
		{"position of the operation", one(set(`1`), set(`x`)), "invalid operation 1 for key: a"},
		{"both conditions", with(func(patch *KVPatch) {
			patch.ExpectedVersion = new(uint64(1))
			patch.ExpectedPrecondition = filter
		}), "not both"},
		{"empty precondition", with(func(patch *KVPatch) { patch.ExpectedPrecondition = &jqf.Filter{} }), "must not be empty"},
		{"too large together", slices.Repeat(one(set(`"`+strings.Repeat("x", 15<<20)+`"`)), 35), "request size must not exceed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := ValidatePatches(tc.patches)
			if tc.expected == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.expected)
		})
	}
}
