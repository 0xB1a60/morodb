package morodb

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

const writeVersionMarker = `{"morodb_internal":true,"type":"write_version"}`

func TestWriteVersion_Set(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	plain := types.KVGet{Keyspace: "ks", Key: "plain"}
	both := types.KVGet{Keyspace: "ks", Key: "both"}
	// large enough to be compressed
	pad := strings.Repeat("x", 2_000)

	given := types.JSON(`{"v":` + writeVersionMarker + `,"l":[` + writeVersionMarker + `]}`)
	res, err := dbs[0].SetKVs(t.Context(), []types.KVSet{
		{Keyspace: plain.Keyspace, Key: plain.Key, Value: given},
		{Keyspace: both.Keyspace, Key: both.Key, Value: types.JSON(`{"pad":"` + pad + `","at":` + writeTimestampMarker + `,"v":` + writeVersionMarker + `}`)},
	})
	require.NoError(t, err)
	require.Contains(t, string(given), writeVersionMarker, "the given value must not change")

	want := fmt.Sprintf(`{"v":%d,"l":[%d]}`, res.Version, res.Version)
	for _, db := range dbs {
		requireValue(t, db, plain, res.Version, want)
	}

	type document struct {
		At string `json:"at"`
		V  uint64 `json:"v"`
	}
	before := requireGet(t, dbs[1], both)
	doc := fromJson[document](t, before.Value)
	require.Equal(t, res.Version, doc.V)
	require.True(t, isValidRFC3339(doc.At))

	// the last log is kept, so the keys are only in the blocks after another write
	requireSet(t, dbs[0], []types.KVSet{{Keyspace: "other", Key: "key", Value: types.JSON(`{}`)}})
	requireCompact(t, dbs[0], defaultCompactionConfig)
	dbs[0].OpenNew()

	requireValue(t, dbs[0], plain, res.Version, want)
	require.Equal(t, string(before.Value), string(requireGet(t, dbs[0], both).Value))
}

// an instance that is behind gets a conflict, the next attempt has to write its own version
func TestWriteVersion_Conflict(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	value := types.JSON(`{"v":` + writeVersionMarker + `}`)

	var wg sync.WaitGroup
	for i, db := range dbs {
		wg.Go(func() {
			for n := range 10 {
				key := types.KVGet{Keyspace: "ks", Key: fmt.Sprintf("%d-%d", i, n)}
				res, err := db.SetKVs(t.Context(), []types.KVSet{{Keyspace: key.Keyspace, Key: key.Key, Value: value}}, WithSetBatch())
				if err != nil {
					t.Errorf("setting %s: %v", key.Key, err)
					return
				}

				kvs, err := db.GetKVs(t.Context(), []types.KVGet{key})
				if err != nil || len(kvs) != 1 {
					t.Errorf("getting %s: %d values, %v", key.Key, len(kvs), err)
					return
				}
				if want := fmt.Sprintf(`{"v":%d}`, res.Version); string(kvs[0].Value) != want || kvs[0].Version != res.Version {
					t.Errorf("%s is %s at version %d, want %s", key.Key, kvs[0].Value, kvs[0].Version, want)
				}
			}
		})
	}
	wg.Wait()
}

func TestWriteVersion_Patch(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	key := types.KVGet{Keyspace: "ks", Key: "a"}
	patch := func(ops ...types.PatchOp) types.KV {
		res, err := db.PatchKVs(t.Context(), []types.KVPatch{{Keyspace: key.Keyspace, Key: key.Key, Ops: ops}})
		require.NoError(t, err)
		require.Len(t, res.Values, 1)
		require.Equal(t, requireGet(t, db, key), res.Values[0], "what is returned must be the same as a get")
		return res.Values[0]
	}

	first := patch(patchSet("created", writeVersionMarker), patchSet("at", writeTimestampMarker), patchRemove("at"))
	require.Equal(t, fmt.Sprintf(`{"created":%d}`, first.Version), string(first.Value))

	second := patch(patchSet("updated", writeVersionMarker))
	require.Greater(t, second.Version, first.Version)
	require.Equal(t, fmt.Sprintf(`{"created":%d,"updated":%d}`, first.Version, second.Version), string(second.Value))
}
