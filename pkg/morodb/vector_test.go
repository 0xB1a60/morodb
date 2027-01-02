package morodb

import (
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/0xB1a60/morodb/internal/vector"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func vectorMarker(value string) string {
	return `{"morodb_internal":true,"type":"vector","value":` + value + `}`
}

func TestVector_ReadAsArray(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	key := types.KVGet{Keyspace: "ks", Key: "a"}
	given := types.JSON(`{"t":"a","v":` + vectorMarker(`[0.10, -2e0]`) + `,"p":{"v":` + vectorMarker(`[3]`) + `,"n":` + writeVersionMarker + `},"at":` + writeTimestampMarker + `}`)
	requireSet(t, dbs[0], []types.KVSet{{Keyspace: key.Keyspace, Key: key.Key, Value: given}})
	require.Contains(t, string(given), "vector", "the given value must not change")

	type document struct {
		V []float64 `json:"v"`
		P struct {
			V []float64 `json:"v"`
			N uint64    `json:"n"`
		} `json:"p"`
	}
	before := requireGet(t, dbs[1], key)
	require.Contains(t, string(before.Value), `"v":[0.10, -2e0]`)
	doc := fromJson[document](t, before.Value)
	require.Equal(t, []float64{3}, doc.P.V)
	require.Equal(t, before.Version, doc.P.N)

	requireSet(t, dbs[0], []types.KVSet{{Keyspace: "other", Key: "key", Value: types.JSON(`{}`)}})
	requireCompact(t, dbs[0], defaultCompactionConfig)
	require.Equal(t, string(before.Value), string(requireGet(t, dbs[0], key).Value))
}

func TestVector_Invalid(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	_, err := db.SetKVs(t.Context(), []types.KVSet{{Keyspace: "ks", Key: "a", Value: types.JSON(`{"l":[` + vectorMarker(`[1]`) + `]}`)}})
	require.EqualError(t, err, "invalid value for key: a: invalid vector at l[0]: it cannot be inside an array")
	require.True(t, isUserErr(err))
	requireMissing(t, db, types.KVGet{Keyspace: "ks", Key: "a"})
}

// operations that are valid on their own can still build an invalid vector
func TestVector_InvalidAfterPatch(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	_, err := db.PatchKVs(t.Context(), []types.KVPatch{{Keyspace: "ks", Key: "a", Ops: []types.PatchOp{
		patchSet("v", `{"morodb_internal":true}`),
		patchSet("v.type", `"vector"`),
	}}})
	require.ErrorContains(t, err, `invalid vector at v: the field "value" is missing`)
	requireMissing(t, db, types.KVGet{Keyspace: "ks", Key: "a"})
}

// requireVectors checks which fields of the document are vectors, and that they have the same numbers as the document
func requireVectors(t *testing.T, db *DatabaseTestImpl, key types.KVGet, want ...string) {
	t.Helper()

	sm, err := db.changelogClient.Sync()
	require.NoError(t, err)
	kvs, stored, err := db.getWithVectorsAt(t.Context(), []types.KVGet{key}, sm)
	require.NoError(t, err)
	require.Len(t, kvs, 1)

	ofKey := stored[key]
	require.ElementsMatch(t, want, lo.Keys(ofKey), string(kvs[0].Value))
	for path, encoded := range ofKey {
		var numbers []float32
		for _, number := range gjson.GetBytes(kvs[0].Value, path).Array() {
			parsed, err := vector.Parse(number.Raw)
			require.NoError(t, err)
			numbers = append(numbers, parsed)
		}
		require.Equal(t, vector.Encode(numbers), encoded, path)
	}
}

// the state of the keys is once in the log and once in the blocks
func TestVector_Patch(t *testing.T) {
	t.Parallel()

	value := types.JSON(`{"t":"a","v":` + vectorMarker(`[1,2]`) + `,"plain":[1,2],"p":{"v":` + vectorMarker(`[3]`) + `,"n":1}}`)
	for _, state := range []string{"log", "blocks"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()

			tests := []struct {
				name string
				ops  []types.PatchOp
				want string
				// vectors are the fields that are still one
				vectors []string
			}{
				{"another field", []types.PatchOp{patchSet("t", `"b"`), patchIncrement("p.n", "1")}, `{"t":"b","v":[1,2],"plain":[1,2],"p":{"v":[3],"n":2}}`, []string{"v", "p.v"}},
				{"another vector", []types.PatchOp{patchSet("v", vectorMarker(`[7,8,9]`))}, `{"t":"a","v":[7,8,9],"plain":[1,2],"p":{"v":[3],"n":1}}`, []string{"v", "p.v"}},
				{"a plain array", []types.PatchOp{patchSet("v", `[7]`), patchSet("v[1]", `8`)}, `{"t":"a","v":[7,8],"plain":[1,2],"p":{"v":[3],"n":1}}`, []string{"p.v"}},
				{"from a plain array", []types.PatchOp{patchSet("plain", vectorMarker(`[5]`))}, `{"t":"a","v":[1,2],"plain":[5],"p":{"v":[3],"n":1}}`, []string{"v", "plain", "p.v"}},
				{"removed", []types.PatchOp{patchRemove("v")}, `{"t":"a","plain":[1,2],"p":{"v":[3],"n":1}}`, []string{"p.v"}},
				{"parent replaced", []types.PatchOp{patchSet("p", `{"w":`+vectorMarker(`[4]`)+`}`)}, `{"t":"a","v":[1,2],"plain":[1,2],"p":{"w":[4]}}`, []string{"v", "p.w"}},
				{"parent removed", []types.PatchOp{patchRemove("p")}, `{"t":"a","v":[1,2],"plain":[1,2]}`, []string{"v"}},
			}

			dbs := NewDatabases(t, 2)
			sets := []types.KVSet{{Keyspace: "ks", Key: "part", Value: value}}
			for _, tt := range tests {
				sets = append(sets, types.KVSet{Keyspace: "ks", Key: tt.name, Value: value})
			}
			requireSet(t, dbs[0], sets)
			if state == "blocks" {
				// the last log is kept, so the keys are only in the blocks after another write
				requireSet(t, dbs[0], []types.KVSet{{Keyspace: "other", Key: "key", Value: types.JSON(`{}`)}})
				requireCompact(t, dbs[0], defaultCompactionConfig)
			}

			for _, tt := range tests {
				key := types.KVGet{Keyspace: "ks", Key: tt.name}
				res, err := dbs[0].PatchKVs(t.Context(), []types.KVPatch{{Keyspace: key.Keyspace, Key: key.Key, Ops: tt.ops}})
				require.NoError(t, err)
				require.Equal(t, tt.want, string(res.Values[0].Value))
				for _, db := range dbs {
					requireValue(t, db, key, res.Version, tt.want)
					requireVectors(t, db, key, tt.vectors...)
				}
			}

			part := types.KVGet{Keyspace: "ks", Key: "part"}
			before := requireGet(t, dbs[0], part)
			for _, op := range []types.PatchOp{patchSet("v[0]", "5"), patchRemove("v[0]"), patchIncrement("p.v[0]", "1"), patchSet("v.x", "1")} {
				_, err := dbs[0].PatchKVs(t.Context(), []types.KVPatch{{Keyspace: "ks", Key: "part", Ops: []types.PatchOp{patchSet("t", `"b"`), op}}})
				require.ErrorContains(t, err, "operation 1")
				require.ErrorContains(t, err, "a part of a vector cannot be changed, only all of it")
			}
			require.Equal(t, before, requireGet(t, dbs[0], part))

			// and after another compaction
			requireSet(t, dbs[0], []types.KVSet{{Keyspace: "other", Key: "key", Value: types.JSON(`{}`)}})
			requireCompact(t, dbs[0], defaultCompactionConfig)
			for _, tt := range tests {
				requireVectors(t, dbs[0], types.KVGet{Keyspace: "ks", Key: tt.name}, tt.vectors...)
			}
			requireVectors(t, dbs[0], part, "v", "p.v")
		})
	}
}

// a full write has only the vectors it declares
func TestVector_WrittenBackAsPlainArray(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	key := types.KVGet{Keyspace: "ks", Key: "a"}
	requireSet(t, db, []types.KVSet{{Keyspace: "ks", Key: "a", Value: types.JSON(`{"v":` + vectorMarker(`[1]`) + `}`)}})
	requireVectors(t, db, key, "v")
	requireSet(t, db, []types.KVSet{{Keyspace: "ks", Key: "a", Value: requireGet(t, db, key).Value}})
	requireVectors(t, db, key)
}
