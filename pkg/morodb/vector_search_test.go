package morodb

import (
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/maintenance"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func requireFilter(t testing.TB, expr string) jqf.Filter {
	t.Helper()

	filter, err := jqf.Parse(expr)
	require.NoError(t, err)
	return *filter
}

// requireList returns the keys that match, and checks that every start key gives the rest of them
func requireList(t testing.TB, db Database, keyspace, expr string, opts ...ListKVOption) []string {
	t.Helper()

	list := func(opts ...ListKVOption) []string {
		keys := make([]string, 0)
		for kv, err := range db.ListKVs(t.Context(), keyspace, opts...) {
			require.NoError(t, err)
			keys = append(keys, kv.Key)
		}
		return keys
	}

	opts = append(slices.Clip(opts), WithListKVValueFilter(requireFilter(t, expr)))
	keys := list(opts...)
	require.True(t, slices.IsSorted(keys))
	if len(keys) != 0 {
		middle := len(keys) / 2
		require.Equal(t, keys[middle+1:], list(append(slices.Clip(opts), WithListKVStartKey(keys[middle]))...))
	}
	return keys
}

// distanceOf is calculated here, to not rely on the code that is tested
func distanceOf(metric string, a, b []float32) float64 {
	var dot, lengthA, lengthB, squares float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		lengthA += x * x
		lengthB += y * y
		squares += (x - y) * (x - y)
	}
	if metric == jqf.MetricCosine {
		return 1 - dot/math.Sqrt(lengthA*lengthB)
	}
	return math.Sqrt(squares)
}

type modelVector struct {
	ID      string               `json:"id"`
	Group   string               `json:"group"`
	Species string               `json:"species"`
	Vectors map[string][]float32 `json:"vectors"`
}

type modelQuery struct {
	ID       string `json:"id"`
	Searches string `json:"searches"`
	Finds    string `json:"finds"`
	Models   map[string]struct {
		Vector []float32 `json:"vector"`
	} `json:"models"`
}

func readTestVectors[T any](t testing.TB, name string) []T {
	t.Helper()

	content, err := os.ReadFile("../../testdata/vectors/" + name + ".json")
	require.NoError(t, err)
	return fromJson[[]T](t, content)
}

// the vectors are of real texts and pictures, and every model has another number of dimensions
func TestVectorSearch_Models(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	rows := map[string][]modelVector{
		"texts":    readTestVectors[modelVector](t, "texts"),
		"pictures": readTestVectors[modelVector](t, "pictures"),
	}

	// half of the documents end in the blocks, and the others in the log
	for _, half := range []int{0, 1} {
		for keyspace, ofKeyspace := range rows {
			var sets []types.KVSet
			for i, row := range ofKeyspace {
				if i%2 != half {
					continue
				}
				value := `{"group":"` + row.Group + row.Species + `","models":{`
				models := slices.Sorted(maps.Keys(row.Vectors))
				for j, model := range models {
					value += lo.Ternary(j == 0, "", ",") + `"` + model + `":` + vectorMarker(jqf.FormatVector(row.Vectors[model]))
				}
				// one field with vectors of a different model in each document, so of different lengths
				value += `},"mixed":` + vectorMarker(jqf.FormatVector(row.Vectors[models[i/2%len(models)]])) + `}`
				sets = append(sets, types.KVSet{Keyspace: keyspace, Key: row.ID, Value: types.JSON(value)})
			}
			requireSet(t, dbs[0], sets)
		}
		if half == 0 {
			requireSet(t, dbs[0], []types.KVSet{{Keyspace: "other", Key: "key", Value: types.JSON(`{}`)}})
			requireCompact(t, dbs[0], defaultCompactionConfig)
		}
	}

	searches := 0
	for _, query := range readTestVectors[modelQuery](t, "queries") {
		for model, ofModel := range query.Models {
			for _, metric := range []string{jqf.MetricCosine, jqf.MetricEuclidean} {
				for _, field := range []string{`models."` + model + `"`, "mixed"} {
					type found struct {
						key, group string
						distance   float64
					}
					var all []found
					wanted := 0
					for i, row := range rows[query.Searches] {
						models := slices.Sorted(maps.Keys(row.Vectors))
						if field == "mixed" && models[i/2%len(models)] != model {
							continue
						}
						group := row.Group + row.Species
						if group == query.Finds {
							wanted++
						}
						all = append(all, found{key: row.ID, group: group, distance: distanceOf(metric, row.Vectors[model], ofModel.Vector)})
					}
					if wanted == 0 || wanted == len(all) {
						continue
					}
					slices.SortFunc(all, func(a, b found) int { return lo.Ternary(a.distance < b.distance, -1, 1) })

					// halfway between two distances, where the last digits do not matter
					limit := strconv.FormatFloat((all[wanted-1].distance+all[wanted].distance)/2, 'g', -1, 64)
					near := lo.Map(all[:wanted], func(item found, _ int) string { return item.key })
					far := lo.Map(all[wanted:], func(item found, _ int) string { return item.key })
					slices.Sort(near)
					slices.Sort(far)

					name := fmt.Sprintf("%s with %s %s in %s", query.ID, model, metric, field)
					text := jqf.FormatVector(ofModel.Vector)
					for _, db := range dbs {
						require.Equal(t, near, requireList(t, db, query.Searches, field+" "+metric+"(< "+limit+") "+text), name)
						require.Equal(t, far, requireList(t, db, query.Searches, field+" "+metric+"(>= "+limit+") "+text), name)
					}
					searches++

					if field != "mixed" && metric == jqf.MetricCosine {
						right := lo.CountBy(all[:wanted], func(item found) bool { return item.group == query.Finds })
						// the share of them in the result and in everything
						require.Greater(t, right*len(all), wanted*wanted, "no better than by chance: %s", name)
					}
				}
			}
		}
	}
	require.Greater(t, searches, 50)
}

// modelDocument is what a random document has, nil vectors are not in it
type modelDocument struct {
	n       int
	v, w    []float32
	isPlain bool // v is written without a marker
}

func (d modelDocument) json() types.JSON {
	value := `{"n":` + strconv.Itoa(d.n)
	if d.v != nil {
		numbers := jqf.FormatVector(d.v)
		value += `,"v":` + lo.Ternary(d.isPlain, numbers, vectorMarker(numbers))
	}
	if d.w != nil {
		value += `,"p":{"w":` + vectorMarker(jqf.FormatVector(d.w)) + `}`
	}
	return types.JSON(value + "}")
}

// within reports whether a field is a vector within the limits
func within(numbers []float32, metric string, query []float32, above, below float64) bool {
	if len(numbers) != len(query) {
		return false
	}
	distance := distanceOf(metric, numbers, query)
	return distance > above && distance < below
}

// random writes, patches, deletes and compactions, after which every search has to find what a plain loop finds
func TestVectorSearch_Random(t *testing.T) {
	t.Parallel()

	seed := rand.Uint64()
	t.Logf("seed: %d", seed)
	random := rand.New(rand.NewPCG(seed, 0))

	dbs := NewDatabases(t, 2)
	documents := map[string]modelDocument{}

	// whole numbers that are not 0, so no distance is at a limit by accident
	randomVector := func(dimensions int) []float32 {
		return lo.Times(dimensions, func(int) float32 {
			return float32(1+random.IntN(9)) * float32(1-2*random.IntN(2))
		})
	}
	randomDocument := func() modelDocument {
		doc := modelDocument{n: random.IntN(4)}
		if random.IntN(5) != 0 {
			doc.v = randomVector(2 + random.IntN(2))
			doc.isPlain = random.IntN(6) == 0
		}
		if random.IntN(2) == 0 {
			doc.w = randomVector(2)
		}
		return doc
	}

	check := func(expected map[string]modelDocument, opts ...ListKVOption) {
		t.Helper()

		v, w := randomVector(2+random.IntN(2)), randomVector(2)
		cosine, euclidean := 0.01+random.Float64()*1.9, 0.5+random.Float64()*12+1e-7
		vText := fmt.Sprintf("v cosine(< %v) %s", cosine, jqf.FormatVector(v))
		wText := fmt.Sprintf("p.w euclidean(> 0.25, < %v) %s", euclidean, jqf.FormatVector(w))
		vMatches := func(d modelDocument) bool {
			return !d.isPlain && within(d.v, jqf.MetricCosine, v, -1, cosine)
		}
		wMatches := func(d modelDocument) bool {
			return within(d.w, jqf.MetricEuclidean, w, 0.25, euclidean)
		}

		for expr, matches := range map[string]func(d modelDocument) bool{
			vText:                       vMatches,
			wText:                       wMatches,
			"n = 1 AND " + vText:        func(d modelDocument) bool { return d.n == 1 && vMatches(d) },
			"n = 1 OR " + vText:         func(d modelDocument) bool { return d.n == 1 || vMatches(d) },
			vText + " OR " + wText:      func(d modelDocument) bool { return vMatches(d) || wMatches(d) },
			vText + " AND " + wText:     func(d modelDocument) bool { return vMatches(d) && wMatches(d) },
			"v not present OR " + wText: func(d modelDocument) bool { return d.v == nil || wMatches(d) },
			"(n > 1 OR " + vText + ") AND (n < 1 OR " + wText + ")": func(d modelDocument) bool {
				return (d.n > 1 || vMatches(d)) && (d.n < 1 || wMatches(d))
			},
		} {
			want := make([]string, 0)
			for _, key := range slices.Sorted(maps.Keys(expected)) {
				if matches(expected[key]) {
					want = append(want, key)
				}
			}
			for _, db := range dbs {
				require.Equal(t, want, requireList(t, db, "ks", expr, opts...), expr)
			}
		}
	}

	change := func() {
		db := dbs[random.IntN(len(dbs))]
		var sets []types.KVSet
		for range 1 + random.IntN(8) {
			key := fmt.Sprintf("key-%02d", random.IntN(60))
			if lo.ContainsBy(sets, func(set types.KVSet) bool { return set.Key == key }) {
				continue
			}
			if _, ok := documents[key]; ok && random.IntN(4) == 0 {
				delete(documents, key)
				sets = append(sets, types.KVSet{Keyspace: "ks", Key: key, IsDeleted: true})
				continue
			}
			documents[key] = randomDocument()
			sets = append(sets, types.KVSet{Keyspace: "ks", Key: key, Value: documents[key].json()})
		}
		requireSet(t, db, sets)

		key, ok := lo.Find(slices.Sorted(maps.Keys(documents)), func(string) bool { return random.IntN(10) == 0 })
		if !ok {
			return
		}
		doc := documents[key]
		doc.n = random.IntN(4)
		ops := []types.PatchOp{patchSet("n", strconv.Itoa(doc.n))}
		if random.IntN(2) == 0 {
			doc.v, doc.isPlain = randomVector(3), false
			ops = append(ops, patchSet("v", vectorMarker(jqf.FormatVector(doc.v))))
		}
		documents[key] = doc
		requirePatch(t, db, types.KVGet{Keyspace: "ks", Key: key}, ops...)
	}

	for round := range 12 {
		for range 6 {
			change()
		}
		check(documents)

		snapshot, err := dbs[0].NewSnapshot(t.Context())
		require.NoError(t, err)
		atSnapshot := maps.Clone(documents)
		for range 3 {
			change()
		}
		check(atSnapshot, WithListKVSnapshot(*snapshot))

		if round%3 == 2 {
			requireCompact(t, dbs[round%2], maintenance.CompactionConfig{MinSize: 100, BlockSize: 16 * 1024})
			check(documents)
		}
	}
}

func TestVectorSearch_Watch(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	watch, err := dbs[1].WatchKVs(t.Context(), types.WatchValue(requireFilter(t, `v cosine(< 0.1) [1, 0]`)))
	require.NoError(t, err)

	near, far := vectorMarker(`[2, 0.1]`), vectorMarker(`[0.1, 2]`)
	requireSet(t, dbs[0], []types.KVSet{
		{Keyspace: "ks", Key: "far", Value: types.JSON(`{"v":` + far + `}`)},
		{Keyspace: "ks", Key: "near", Value: types.JSON(`{"v":` + near + `}`)},
		{Keyspace: "ks", Key: "plain", Value: types.JSON(`{"v":[2, 0.1]}`)},
		{Keyspace: "ks", Key: "other length", Value: types.JSON(`{"v":` + vectorMarker(`[2, 0.1, 0]`) + `}`)},
	})
	version := requirePatch(t, dbs[0], types.KVGet{Keyspace: "ks", Key: "far"}, patchSet("v", near))

	got := make(map[string]uint64)
	for len(got) < 2 {
		select {
		case res := <-watch:
			require.NoError(t, res.Err)
			for _, value := range res.Values {
				require.NotContains(t, got, value.Key)
				require.JSONEq(t, `{"v":[2, 0.1]}`, string(value.Value))
				got[value.Key] = value.Version
			}
		case <-time.After(30 * time.Second):
			require.FailNow(t, "no change was sent", got)
		}
	}
	require.Equal(t, version, got["far"])
	require.Contains(t, got, "near")
}

// the state of the keys is once in the log and once in the blocks
func TestVectorSearch_ExplainAndPreconditions(t *testing.T) {
	t.Parallel()

	for _, state := range []string{"log", "blocks"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()

			db := NewDatabases(t, 1)[0]
			requireSet(t, db, []types.KVSet{
				{Keyspace: "ks", Key: "a", Value: types.JSON(`{"v":` + vectorMarker(`[3, 0]`) + `}`)},
				{Keyspace: "ks", Key: "b", Value: types.JSON(`{"v":[3, 0]}`)},
			})
			if state == "blocks" {
				requireSet(t, db, []types.KVSet{{Keyspace: "other", Key: "key", Value: types.JSON(`{"text":"` + strings.Repeat("a", 200) + `"}`)}})
				requireCompact(t, db, defaultCompactionConfig)
			}

			near, far := requireFilter(t, `v euclidean(< 5) [0, 4.5]`), requireFilter(t, `v euclidean(<= 5) [0, 4]`)
			traced, err := db.ExplainFilterKVs(t.Context(), near, []types.KVGet{{Keyspace: "ks", Key: "a"}, {Keyspace: "ks", Key: "b"}})
			require.NoError(t, err)
			require.Len(t, traced, 2)
			require.Equal(t, []string{"FAIL", "Expected: euclidean < 5", "Actual: 5.40833"}, traced[0].Trace.Children[0].Props)
			require.Equal(t, []string{"FAIL", "Expected: euclidean < 5", "Actual: not a vector, it was written without the marker"},
				traced[1].Trace.Children[0].Props)
			traced, err = db.ExplainFilterKVs(t.Context(), far, []types.KVGet{{Keyspace: "ks", Key: "a"}})
			require.NoError(t, err)
			require.Equal(t, []string{"PASS", "Actual: 5"}, traced[0].Trace.Children[0].Props)

			// a set
			_, err = db.SetKVs(t.Context(), []types.KVSet{{Keyspace: "ks", Key: "a", Value: types.JSON(`{}`), ExpectedPrecondition: &near}})
			requirePreconditionFailed(t, err)
			// a patch
			patch := types.KVPatch{Keyspace: "ks", Key: "a", Ops: []types.PatchOp{patchSet("n", "1")}, ExpectedPrecondition: &near}
			_, err = db.PatchKVs(t.Context(), []types.KVPatch{patch})
			requirePreconditionFailed(t, err)
			patch.ExpectedPrecondition = &far
			_, err = db.PatchKVs(t.Context(), []types.KVPatch{patch})
			require.NoError(t, err)
			requireVectors(t, db, types.KVGet{Keyspace: "ks", Key: "a"}, "v")
			// a check of a transaction
			write := types.KVWrite{Keyspace: "ks", Key: "c", Value: types.JSON(`{}`)}
			_, err = db.TransactKVs(t.Context(), []types.KVCheck{{Keyspace: "ks", Key: "b", ExpectedPrecondition: &far}}, []types.KVWrite{write}, nil)
			requirePreconditionFailed(t, err)
			requireTransact(t, db, []types.KVCheck{{Keyspace: "ks", Key: "a", ExpectedPrecondition: &far}}, write)
		})
	}
}
