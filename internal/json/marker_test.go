package json

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
)

func TestSetMarkers(t *testing.T) {
	t.Parallel()

	for name, in := range map[string]string{
		"field":                       `{"a":T}`,
		"nested":                      `{"a":{"b":{"c":T}},"d":1}`,
		"arrays":                      `{"l":[1,{"at":T},[T,V]],"x":V}`,
		"both in one object":          `{"v":V,"a":T,"w":V}`,
		"number as a name":            `{"0":{"1":T},"-1":V}`,
		"empty names":                 `{"x":1,"":{"y":2,"":{"":{"":T,"a":[V]}}},"b":T}`,
		"names with a special syntax": `{"a.b":T,"*":T,"?":V,"a|b":T,"#":T,"@this":V,"!a":T,":1":T,"{[":T}`,
		"escaped names":               `{"a\\b":T,"a\"b":V,"\u0061":T,"ключ":T}`,
		"the rest stays as written":   "{ \"a\": 1.0,\n \"b\": T , \"c\":\"\\u0041\", \"d\":1e2, \"e\" : V }",
		"extra field in the marker":   `{"a":{"morodb_internal":true,"type":"write_version","x":V}}`,
		"repeated names without one":  `{"a":1,"a":2,"b":V}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			doc := strings.NewReplacer("T", ts, "V", version).Replace(in)
			val := []byte(doc)
			analysis := requireAnalyze(t, doc)

			got, err := SetWriteVersion(val, analysis.WriteVersionPaths, math.MaxUint64)
			require.NoError(t, err)
			// the paths of the timestamps are still the same. The time is written in UTC
			got, err = SetWriteTimestamp(got, analysis.WriteTimestampPaths,
				time.Date(2026, 12, 27, 12, 0, 0, 5, time.FixedZone("", 2*60*60)))
			require.NoError(t, err)

			want := strings.NewReplacer("T", `"2026-12-27T10:00:00Z"`, "V", "18446744073709551615").Replace(in)
			require.Equal(t, want, string(got))
			require.Equal(t, doc, string(val), "the given value must not change")
		})
	}
}

func TestSetMarkers_MarkerWithSpaces(t *testing.T) {
	t.Parallel()

	in := `{"a": { "type": "write_version", "morodb_internal": true } }`
	got, err := SetWriteVersion([]byte(in), requireAnalyze(t, in).WriteVersionPaths, 7)
	require.NoError(t, err)
	require.Equal(t, `{"a": 7 }`, string(got))
}

func TestSetVectors(t *testing.T) {
	t.Parallel()

	in := `{"t": "a", "v": ` + vectorOf(`[1.0, -2e-1]`) + ` , "p":{"v":` + vectorOf(`[3]`) + `,"at":` + ts + `}}`
	analysis := requireAnalyze(t, in)
	got, err := SetVectors([]byte(in), analysis.Vectors)
	require.NoError(t, err)
	resolved := `{"t": "a", "v": [1.0, -2e-1] , "p":{"v":[3],"at":` + ts + `}}`
	require.Equal(t, resolved, string(got))

	// and back
	got, err = WrapVectors(got, lo.Map(analysis.Vectors, func(item Vector, _ int) []string { return item.Path }))
	require.NoError(t, err)
	require.Equal(t, in, string(got))

	got, err = SetVectors([]byte(`{"a":1}`), nil)
	require.NoError(t, err)
	require.Equal(t, `{"a":1}`, string(got))
}

func TestWrapVectors_NotAnArray(t *testing.T) {
	t.Parallel()

	for _, doc := range []string{`{}`, `{"v":1}`, `{"v":{"x":1}}`, `{"v":[1]}`} {
		_, err := WrapVectors([]byte(doc), [][]string{{"v", "x"}})
		require.Error(t, err)
	}
}
