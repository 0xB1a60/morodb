package json

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bytedance/sonic"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/vector"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/writemarker"
)

const (
	ts      = `{"morodb_internal":true,"type":"write_timestamp"}`
	version = `{"morodb_internal":true,"type":"write_version"}`
)

func vectorOf(value string) string {
	return `{"morodb_internal":true,"type":"vector","value":` + value + `}`
}

func requireAnalyze(t *testing.T, in string) Analysis {
	t.Helper()

	got, err := Analyze([]byte(in))
	require.NoError(t, err)
	return got
}

// timestampPaths returns the paths with a string for every name and an int for every index
func timestampPaths(t *testing.T, in string) [][]any {
	t.Helper()

	return lo.Map(requireAnalyze(t, in).WriteTimestampPaths, func(path []jqf.PathSegment, _ int) []any {
		return lo.Map(path, func(segment jqf.PathSegment, _ int) any {
			if segment.Index != nil {
				return *segment.Index
			}
			return segment.Key
		})
	})
}

func TestAnalyze_NoMarkerReturnsEmptyAnalysis(t *testing.T) {
	t.Parallel()

	for _, in := range []string{
		`{}`,
		`{"a":1}`,
		`{"a":{"b":[1,2,3]}}`,
		`{"type":"write_timestamp"}`,
		`not even json`,
		``,
	} {
		t.Run(in, func(t *testing.T) {
			require.Empty(t, requireAnalyze(t, in))
		})
	}
}

func TestAnalyze_NilInput(t *testing.T) {
	t.Parallel()

	require.NotPanics(t, func() {
		got, err := Analyze(nil)
		require.NoError(t, err)
		require.Empty(t, got)
	})
}

func TestAnalyze_TimestampAtRoot(t *testing.T) {
	t.Parallel()

	// a top level marker is not resolved
	require.Empty(t, requireAnalyze(t, ts))
	require.Empty(t, requireAnalyze(t, version))

	// only the top level is skipped, a field with an empty name is not
	require.Equal(t, [][]any{{""}}, timestampPaths(t, `{"":`+ts+`}`))
}

func TestAnalyze_NestedPaths(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want [][]any
	}{
		{"top level field", `{"created":` + ts + `}`, [][]any{{"created"}}},
		{"two levels", `{"a":{"b":` + ts + `}}`, [][]any{{"a", "b"}}},
		{"three levels", `{"a":{"b":{"c":` + ts + `}}}`, [][]any{{"a", "b", "c"}}},
		{"array element", `{"items":[` + ts + `]}`, [][]any{{"items", 0}}},
		{"second array element", `{"items":[1,` + ts + `]}`, [][]any{{"items", 1}}},
		{"object inside array", `{"items":[{"x":1},{"at":` + ts + `}]}`, [][]any{{"items", 1, "at"}}},
		{"array inside array", `{"m":[[1,2],[3,` + ts + `]]}`, [][]any{{"m", 1, 1}}},
		{"array inside object inside array", `{"a":[{"b":[` + ts + `]}]}`, [][]any{{"a", 0, "b", 0}}},
		{
			"several timestamps keep document order",
			`{"a":` + ts + `,"b":{"c":` + ts + `},"d":[` + ts + `]}`,
			[][]any{{"a"}, {"b", "c"}, {"d", 0}},
		},
		{
			// a top level write timestamp is not resolved, but the ones inside it are
			"root timestamp is skipped, nested is found",
			`{"morodb_internal":true,"type":"write_timestamp","inner":` + ts + `}`,
			[][]any{{"inner"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, timestampPaths(t, tt.in))
		})
	}
}

func TestAnalyze_BuildOutputIsRecognised(t *testing.T) {
	t.Parallel()

	raw, err := sonic.Marshal(map[string]any{
		"created": writemarker.Timestamp(),
		"version": writemarker.Version(),
		"name":    "x",
	})
	require.NoError(t, err)

	require.Equal(t, Analysis{
		WriteTimestampPaths: [][]jqf.PathSegment{{{Key: "created"}}},
		WriteVersionPaths:   [][]jqf.PathSegment{{{Key: "version"}}},
	}, requireAnalyze(t, string(raw)))
}

func TestAnalyze_NotATimestamp(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"marker false":               `{"a":{"morodb_internal":false,"type":"write_timestamp"}}`,
		"missing type":               `{"a":{"morodb_internal":true}}`,
		"missing marker":             `{"a":{"type":"write_timestamp"}}`,
		"marker as plain string":     `{"a":"morodb_internal"}`,
		"marker as key of scalar":    `{"morodb_internal":true}`,
		"marker inside array":        `{"a":[{"morodb_internal":true}]}`,
		"marker null":                `{"a":{"morodb_internal":null,"type":"write_timestamp"}}`,
		"any other field":            `{"a":{"morodb_internal":true,"type":"write_timestamp","b":1}}`,
		"marker key differs in case": `{"a":{"Morodb_Internal":true,"type":"write_timestamp"}}`,
		"marker present in a string": `{"note":"has morodb_internal in text"}`,
		"scalars and null":           `{"a":null,"b":1,"c":"s","d":true,"morodb_internal_x":1}`,
		"timestamp as an object key": `{"{\"morodb_internal\":true,\"type\":\"write_timestamp\"}":1}`,
	}

	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			require.Empty(t, requireAnalyze(t, in))
		})
	}
}

// Build() produces a boolean true; other truthy JSON values are user data, not a placeholder.
func TestAnalyze_OnlyBooleanTrueMarkerCounts(t *testing.T) {
	t.Parallel()

	for name, in := range map[string]string{
		"string true": `{"a":{"morodb_internal":"true","type":"write_timestamp"}}`,
		"number one":  `{"a":{"morodb_internal":1,"type":"write_timestamp"}}`,
		"string yes":  `{"a":{"morodb_internal":"1","type":"write_timestamp"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			require.Empty(t, requireAnalyze(t, in))
		})
	}
}

func TestAnalyze_InvalidJSONDoesNotPanic(t *testing.T) {
	t.Parallel()

	for _, in := range []string{
		`{"morodb_internal"`,
		`{"a":{"morodb_internal":true,"type":"write_timestamp"`,
		`morodb_internal`,
		`{"a":` + ts,
		`[morodb_internal`,
	} {
		t.Run(in, func(t *testing.T) {
			require.NotPanics(t, func() { _, _ = Analyze([]byte(in)) })
		})
	}
}

func TestAnalyze_DoesNotModifyInput(t *testing.T) {
	t.Parallel()

	in := []byte(`{"a":` + ts + `}`)
	snapshot := append([]byte(nil), in...)

	_, err := Analyze(in)
	require.NoError(t, err)

	require.Equal(t, snapshot, in)
}

func TestAnalyze_SpecialCharactersInKeys(t *testing.T) {
	t.Parallel()

	for _, key := range []string{
		"a.b", "a*b", "a?b", `a\b`, `a\|b`, "a|b", "a#b", "@pretty", "!a", ":1", "{[", "a b", `a"b`, "0", "", "ключ",
	} {
		t.Run(key, func(t *testing.T) {
			raw, err := sonic.Marshal(map[string]any{key: writemarker.Timestamp()})
			require.NoError(t, err)

			require.Equal(t, [][]any{{key}}, timestampPaths(t, string(raw)))
		})
	}
}

func TestAnalyze_ArrayPaths(t *testing.T) {
	t.Parallel()

	raw := fmt.Sprintf(`{"list":[1,{"at":%s},[%s]],"x":%s}`, ts, ts, ts)

	require.Equal(t, [][]any{{"list", 1, "at"}, {"list", 2, 0}, {"x"}}, timestampPaths(t, raw))
}

func TestAnalyze_LargeDocument(t *testing.T) {
	t.Parallel()

	items := make([]any, 0, 2_000)
	for i := range 2_000 {
		items = append(items, map[string]any{"id": i, "at": writemarker.Timestamp()})
	}
	raw, err := sonic.Marshal(map[string]any{"items": items})
	require.NoError(t, err)

	got := timestampPaths(t, string(raw))

	require.Len(t, got, 2_000)
	require.Equal(t, []any{"items", 0, "at"}, got[0])
	require.Equal(t, []any{"items", 1999, "at"}, got[1999])
}

// a write timestamp is exactly {"morodb_internal":true,"type":"write_timestamp"}: an object with any other field is
// ordinary data, only markers nested inside it are resolved
func TestAnalyze_MarkerWithExtraFieldIsNotMarker(t *testing.T) {
	t.Parallel()

	doc := `{"a":{"morodb_internal":true,"type":"write_timestamp","x":` + ts + `}}`
	require.Equal(t, [][]any{{"a", "x"}}, timestampPaths(t, doc))

	doc = `{"a":{"morodb_internal":true,"type":"write_timestamp","x":1}}`
	require.Empty(t, requireAnalyze(t, doc))
}

func TestAnalyze_RepeatedNames(t *testing.T) {
	t.Parallel()

	for _, in := range []string{
		`{"a":` + version + `,"a":1}`,
		`{"a":1,"a":` + version + `}`,
		`{"a":` + ts + `,"a":` + ts + `}`,
		`{"a":` + ts + `,"\u0061":1}`,
		`{"a":1,"a":{"b":[` + ts + `]}}`,
		`{"x":[{"a":{"b":` + ts + `},"a":1}]}`,
		`[{"a":1,"a":` + ts + `}]`,
	} {
		t.Run(in, func(t *testing.T) {
			_, err := Analyze([]byte(in))
			require.ErrorContains(t, err, `the field name "a" is repeated`)
		})
	}

	// only the names on the path to a marker matter
	require.Equal(t, [][]any{{"b", "c"}}, timestampPaths(t, `{"a":1,"a":2,"b":{"a":1,"a":2,"c":`+ts+`}}`))
	require.Empty(t, requireAnalyze(t, `{"a":1,"a":"morodb_internal"}`))
}

func TestAnalyze_UnknownType(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		`{"a":{"morodb_internal":true,"type":"vektor"}}`:                  `an object with "morodb_internal" at a has the unknown type "vektor"`,
		`{"a":{"morodb_internal":true,"type":"vektor","value":[1]}}`:      `an object with "morodb_internal" at a has the unknown type "vektor"`,
		`{"a":[{"b":{"type":"Write_Timestamp","morodb_internal":true}}]}`: `an object with "morodb_internal" at a[0].b has the unknown type "Write_Timestamp"`,
		`{"a":{"morodb_internal":true,"type":1}}`:                         `an object with "morodb_internal" at a has the unknown type "1"`,
		`{"morodb_internal":true,"type":"vektor"}`:                        `an object with "morodb_internal" has the unknown type "vektor"`,
	} {
		t.Run(in, func(t *testing.T) {
			_, err := Analyze([]byte(in))
			require.EqualError(t, err, want)
		})
	}
}

func TestAnalyze_Vectors(t *testing.T) {
	t.Parallel()

	in := `{"title":"a","v":` + vectorOf(`[0.10, -2e0 ,3]`) + `,"product":{"texts":{"v":` + vectorOf(`[1]`) + `}},"at":` + ts + `}`
	got := requireAnalyze(t, in)
	require.Equal(t, []Vector{
		{Path: []string{"v"}, Value: `[0.10, -2e0 ,3]`, Encoded: vector.Encode([]float32{0.1, -2, 3})},
		{Path: []string{"product", "texts", "v"}, Value: `[1]`, Encoded: vector.Encode([]float32{1})},
	}, got.Vectors)
	require.Len(t, got.WriteTimestampPaths, 1)

	// the order of the fields does not matter
	got = requireAnalyze(t, `{"v":{"value":[1],"type":"vector","morodb_internal":true}}`)
	require.Len(t, got.Vectors, 1)

	// not a marker
	require.Empty(t, requireAnalyze(t, `{"v":{"value":[1],"type":"vector","morodb_internal":false}}`))
	require.Empty(t, requireAnalyze(t, `{"morodb_internal":{"value":[1],"type":"vector"}}`))
}

func TestAnalyze_VectorFromGo(t *testing.T) {
	t.Parallel()

	raw, err := sonic.Marshal(map[string]any{"v": writemarker.Vector([]float32{0.1, 1e-7})})
	require.NoError(t, err)
	require.Equal(t, vector.Encode([]float32{0.1, 1e-7}), requireAnalyze(t, string(raw)).Vectors[0].Encoded)
}

func TestAnalyze_InvalidVector(t *testing.T) {
	t.Parallel()

	tooMany := "[" + strings.Repeat("1,", vector.MaxDimensions) + "1]"
	for name, tt := range map[string]struct{ in, want string }{
		"another field":     {`{"v":{"morodb_internal":true,"type":"vector","value":[1],"model":"x"}}`, `invalid vector at v: it can only have the fields "morodb_internal", "type" and "value"`},
		"repeated value":    {`{"v":{"morodb_internal":true,"type":"vector","value":[1],"value":[2]}}`, `invalid vector at v: a field is repeated`},
		"repeated type":     {`{"v":{"morodb_internal":true,"type":"vector","type":"write_version","value":[1]}}`, `invalid vector at v: a field is repeated`},
		"repeated internal": {`{"v":{"morodb_internal":true,"morodb_internal":false,"type":"vector","value":[1]}}`, `invalid vector at v: a field is repeated`},
		"no value":          {`{"v":{"morodb_internal":true,"type":"vector"}}`, `invalid vector at v: the field "value" is missing`},
		"null":              {`{"v":` + vectorOf(`null`) + `}`, `invalid vector at v: the field "value" must be an array of numbers`},
		"base64":            {`{"v":` + vectorOf(`"AAAA"`) + `}`, `invalid vector at v: the field "value" must be an array of numbers`},
		"empty":             {`{"v":` + vectorOf(`[]`) + `}`, `invalid vector at v: it must have at least one number`},
		"null element":      {`{"v":` + vectorOf(`[1,null]`) + `}`, `invalid vector at v: element 1 is not a number`},
		"nested":            {`{"v":` + vectorOf(`[[1]]`) + `}`, `invalid vector at v: element 0 is not a number`},
		"too large":         {`{"v":` + vectorOf(`[1,-1e39]`) + `}`, `invalid vector at v: the number -1e39 is too large for a float32`},
		"too many":          {`{"v":` + vectorOf(tooMany) + `}`, `invalid vector at v: it can have at most 4096 numbers`},
		"document":          {vectorOf(`[1]`), `invalid vector: it cannot be the whole document`},
		"element":           {`{"v":[` + vectorOf(`[1]`) + `]}`, `invalid vector at v[0]: it cannot be inside an array`},
		"in an element":     {`{"chunks":[{"v":` + vectorOf(`[1]`) + `}]}`, `invalid vector at chunks[0].v: it cannot be inside an array`},
		"repeated name":     {`{"v":` + vectorOf(`[1]`) + `,"v":1}`, `the field name "v" is repeated, a marker under it cannot be replaced`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Analyze([]byte(tt.in))
			require.EqualError(t, err, tt.want)
		})
	}
}

func TestAnalyze_LargestVector(t *testing.T) {
	t.Parallel()

	in := `{"v":` + vectorOf("["+strings.Repeat("1,", vector.MaxDimensions-1)+"1]") + `}`
	require.Equal(t, vector.MaxDimensions, vector.Dimensions(requireAnalyze(t, in).Vectors[0].Encoded))
}

func TestAnalyzePart(t *testing.T) {
	t.Parallel()

	// a marker can be the whole part, and its path is that in the document
	got, err := AnalyzePart([]byte(vectorOf(`[1]`)), []jqf.PathSegment{{Key: "a"}, {Key: "b"}})
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b"}, got.Vectors[0].Path)

	_, err = AnalyzePart([]byte(`{"v":`+vectorOf(`[1]`)+`}`), []jqf.PathSegment{{Key: "a"}, {Index: new(2)}})
	require.EqualError(t, err, "invalid vector at a[2].v: it cannot be inside an array")
}
