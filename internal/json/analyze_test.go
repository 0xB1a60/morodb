package json

import (
	"fmt"
	"testing"

	"github.com/bytedance/sonic"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/sjson"

	"github.com/0xB1a60/morodb/pkg/morodb/writetimestamp"
)

const ts = `{"morodb_internal":true,"type":"write_timestamp"}`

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
			got := Analyze([]byte(in))

			require.Empty(t, got.WriteTimestampPaths)
		})
	}
}

func TestAnalyze_NilInput(t *testing.T) {
	t.Parallel()

	require.NotPanics(t, func() {
		require.Empty(t, Analyze(nil).WriteTimestampPaths)
	})
}

func TestAnalyze_TimestampAtRoot(t *testing.T) {
	t.Parallel()

	// a top level write timestamp is not resolved
	require.Empty(t, Analyze([]byte(ts)).WriteTimestampPaths)

	// only the top level is skipped, a field with an empty name is not
	require.Equal(t, []string{""}, Analyze([]byte(`{"":`+ts+`}`)).WriteTimestampPaths)
}

func TestAnalyze_NestedPaths(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"top level field", `{"created":` + ts + `}`, []string{"created"}},
		{"two levels", `{"a":{"b":` + ts + `}}`, []string{"a.b"}},
		{"three levels", `{"a":{"b":{"c":` + ts + `}}}`, []string{"a.b.c"}},
		{"array element", `{"items":[` + ts + `]}`, []string{"items.0"}},
		{"second array element", `{"items":[1,` + ts + `]}`, []string{"items.1"}},
		{"object inside array", `{"items":[{"x":1},{"at":` + ts + `}]}`, []string{"items.1.at"}},
		{"array inside array", `{"m":[[1,2],[3,` + ts + `]]}`, []string{"m.1.1"}},
		{"array inside object inside array", `{"a":[{"b":[` + ts + `]}]}`, []string{"a.0.b.0"}},
		{
			"several timestamps keep document order",
			`{"a":` + ts + `,"b":{"c":` + ts + `},"d":[` + ts + `]}`,
			[]string{"a", "b.c", "d.0"},
		},
		{
			// a top level write timestamp is not resolved, but the ones inside it are
			"root timestamp is skipped, nested is found",
			`{"morodb_internal":true,"type":"write_timestamp","inner":` + ts + `}`,
			[]string{"inner"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, Analyze([]byte(tt.in)).WriteTimestampPaths)
		})
	}
}

func TestAnalyze_BuildOutputIsRecognised(t *testing.T) {
	t.Parallel()

	raw, err := sonic.Marshal(map[string]any{
		"created": writetimestamp.Build(),
		"name":    "x",
	})
	require.NoError(t, err)

	got := Analyze(raw)

	require.Equal(t, []string{"created"}, got.WriteTimestampPaths)
}

func TestAnalyze_NotATimestamp(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"marker false":               `{"a":{"morodb_internal":false,"type":"write_timestamp"}}`,
		"wrong type":                 `{"a":{"morodb_internal":true,"type":"something_else"}}`,
		"missing type":               `{"a":{"morodb_internal":true}}`,
		"missing marker":             `{"a":{"type":"write_timestamp"}}`,
		"marker as plain string":     `{"a":"morodb_internal"}`,
		"marker as key of scalar":    `{"morodb_internal":true}`,
		"marker inside array":        `{"a":[{"morodb_internal":true}]}`,
		"marker null":                `{"a":{"morodb_internal":null,"type":"write_timestamp"}}`,
		"type is not a string":       `{"a":{"morodb_internal":true,"type":1}}`,
		"type differs in case":       `{"a":{"morodb_internal":true,"type":"Write_Timestamp"}}`,
		"marker key differs in case": `{"a":{"Morodb_Internal":true,"type":"write_timestamp"}}`,
		"marker present in a string": `{"note":"has morodb_internal in text"}`,
		"scalars and null":           `{"a":null,"b":1,"c":"s","d":true,"morodb_internal_x":1}`,
		"timestamp as an object key": `{"{\"morodb_internal\":true,\"type\":\"write_timestamp\"}":1}`,
	}

	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			require.Empty(t, Analyze([]byte(in)).WriteTimestampPaths)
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
			require.Empty(t, Analyze([]byte(in)).WriteTimestampPaths)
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
			require.NotPanics(t, func() { _ = Analyze([]byte(in)) })
		})
	}
}

func TestAnalyze_DoesNotModifyInput(t *testing.T) {
	t.Parallel()

	in := []byte(`{"a":` + ts + `}`)
	snapshot := append([]byte(nil), in...)

	_ = Analyze(in)

	require.Equal(t, snapshot, in)
}

func TestAnalyze_EscapesSpecialCharactersInKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		key  string
		want string
	}{
		{"plain", "created", "created"},
		{"dot", "a.b", `a\.b`},
		{"star", "a*b", `a\*b`},
		{"question mark", "a?b", `a\?b`},
		{"backslash", `a\b`, `a\\b`},
		{"all of them", `a.*?\b`, `a\.\*\?\\b`},
		{"pipe", "a|b", `a\|b`},
		{"escaped pipe", `a\|b`, `a\\\|b`},
		{"hash", "a#b", `a\#b`},
		{"modifier", "@pretty", `\@pretty`},
		{"exclamation mark", "!a", `\!a`},
		{"colon", ":1", `\:1`},
		{"brackets", "{[", `\{\[`},
		{"space", "a b", "a b"},
		{"non ascii", "ключ", "ключ"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := sonic.Marshal(map[string]any{tt.key: writetimestamp.Build()})
			require.NoError(t, err)

			require.Equal(t, []string{tt.want}, Analyze(raw).WriteTimestampPaths)
		})
	}
}

func TestAnalyze_ArrayPathsCanBeAppliedWithSjson(t *testing.T) {
	t.Parallel()

	raw := []byte(fmt.Sprintf(`{"list":[1,{"at":%s},[%s]],"x":%s}`, ts, ts, ts))

	paths := Analyze(raw).WriteTimestampPaths
	require.Equal(t, []string{"list.1.at", "list.2.0", "x"}, paths)

	out := raw
	for _, p := range paths {
		var err error
		out, err = sjson.SetBytes(out, p, "T")
		require.NoError(t, err)
	}

	require.JSONEq(t, `{"list":[1,{"at":"T"},["T"]],"x":"T"}`, string(out))
}

func TestAnalyze_LargeDocument(t *testing.T) {
	t.Parallel()

	items := make([]any, 0, 2_000)
	for i := range 2_000 {
		items = append(items, map[string]any{"id": i, "at": writetimestamp.Build()})
	}
	raw, err := sonic.Marshal(map[string]any{"items": items})
	require.NoError(t, err)

	got := Analyze(raw).WriteTimestampPaths

	require.Len(t, got, 2_000)
	require.Equal(t, "items.0.at", got[0])
	require.Equal(t, "items.1999.at", got[1999])
}

// a write timestamp is exactly {"morodb_internal":true,"type":"write_timestamp"}: an object with any other field is
// ordinary data, only markers nested inside it are resolved
func TestAnalyze_MarkerWithExtraFieldIsNotMarker(t *testing.T) {
	t.Parallel()

	doc := `{"a":{"morodb_internal":true,"type":"write_timestamp","x":` + ts + `}}`
	require.Equal(t, []string{"a.x"}, Analyze([]byte(doc)).WriteTimestampPaths)

	doc = `{"a":{"morodb_internal":true,"type":"write_timestamp","x":1}}`
	require.Empty(t, Analyze([]byte(doc)).WriteTimestampPaths)
}
