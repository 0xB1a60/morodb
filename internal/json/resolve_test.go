package json

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var resolveTime = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

const resolved = `"2026-12-27T10:00:00Z"`

func TestResolveWriteTimestamps(t *testing.T) {
	t.Parallel()

	for name, in := range map[string]string{
		"field":                       `{"a":` + ts + `}`,
		"nested":                      `{"a":{"b":{"c":` + ts + `}},"d":1}`,
		"arrays":                      `{"l":[1,{"at":` + ts + `},[` + ts + `]],"x":` + ts + `}`,
		"number as a name":            `{"0":{"1":` + ts + `},"-1":` + ts + `}`,
		"empty name":                  `{"":` + ts + `}`,
		"empty names":                 `{"":{"":` + ts + `},"b":` + ts + `}`,
		"many empty names":            `{"x":1,"":{"y":2,"":{"":{"":` + ts + `,"a":[` + ts + `]}}},"b":` + ts + `}`,
		"names with a special syntax": `{"a.b":` + ts + `,"*":` + ts + `,"?":` + ts + `,"a|b":` + ts + `,"#":` + ts + `,"@this":` + ts + `,"!a":` + ts + `,":1":` + ts + `,"{[":` + ts + `}`,
		"escaped names":               `{"a\\b":` + ts + `,"a\"b":` + ts + `,"\u0061":` + ts + `,"ключ":` + ts + `}`,
		"the rest stays as written":   "{ \"a\": 1.0,\n \"b\": " + ts + " , \"c\":\"\\u0041\", \"d\":1e2 }",
		"extra field in the marker":   `{"a":{"morodb_internal":true,"type":"write_timestamp","x":` + ts + `}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := ResolveWriteTimestamps([]byte(in), Analyze([]byte(in)).WriteTimestampPaths, resolveTime)

			require.Equal(t, strings.ReplaceAll(in, ts, resolved), string(got))
		})
	}
}

func TestResolveWriteTimestamps_MarkerWithSpaces(t *testing.T) {
	t.Parallel()

	in := []byte(`{"a": { "type": "write_timestamp", "morodb_internal": true } }`)
	got := ResolveWriteTimestamps(in, Analyze(in).WriteTimestampPaths, resolveTime)

	want := `{"a": ` + resolved + ` }`
	require.Equal(t, want, string(got))
}

func TestResolveWriteTimestamps_DoesNotModifyInput(t *testing.T) {
	t.Parallel()

	in := `{"a":` + ts + `,"b":1}`
	val := []byte(in)
	ResolveWriteTimestamps(val, []string{"a"}, resolveTime)
	require.Equal(t, in, string(val))
}

// a path can lead to another field with the same name, whose value must not be lost
func TestResolveWriteTimestamps_RepeatedNames(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		`{"a":` + ts + `,"a":` + ts + `}`:          `{"a":` + resolved + `,"a":` + ts + `}`,
		`{"a":` + ts + `,"a":1}`:                   `{"a":` + resolved + `,"a":1}`,
		`{"a":1,"a":` + ts + `}`:                   `{"a":1,"a":` + ts + `}`,
		`{"a":{"b":1},"a":{"c":` + ts + `}}`:       `{"a":{"b":1},"a":{"c":` + resolved + `}}`,
		`{"a":1,"b":` + ts + `,"a":` + ts + `}`:    `{"a":1,"b":` + resolved + `,"a":` + ts + `}`,
		`{"a":{"b":` + ts + `},"a":` + ts + `}`:    `{"a":{"b":` + resolved + `},"a":` + ts + `}`,
		`{"":1,"":{"":` + ts + `},"b":` + ts + `}`: `{"":1,"":{"":` + resolved + `},"b":` + resolved + `}`,
	} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()

			got := ResolveWriteTimestamps([]byte(in), Analyze([]byte(in)).WriteTimestampPaths, resolveTime)

			require.Equal(t, want, string(got))
		})
	}
}
