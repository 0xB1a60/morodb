package jqf

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/0xB1a60/morodb/internal/vector"
)

// testVectors has the distance to every query of the same length
type testVectors map[string]VectorDistance

func (v testVectors) Distance(path, _ string, query []byte) (VectorDistance, bool) {
	d, ok := v[path]
	if d.Dimensions != vector.Dimensions(query) {
		d.Distance = math.NaN()
	}
	return d, ok
}

func TestParse_Vector(t *testing.T) {
	t.Parallel()

	f, err := Parse(`embeddings1 cosine ( < 0.3,>=0.05 ) [0.12, -0.5, 1.2e-05, 1E+2, 7]`)
	require.NoError(t, err)
	require.Len(t, f.Root.Conditions, 1)
	c := f.Root.Conditions[0]
	require.Equal(t, MetricCosine, c.Operator)
	value, ok := c.Value.(VectorValue)
	require.True(t, ok)
	require.Equal(t, []VectorLimit{{">=", 0.05}, {"<", 0.3}}, value.Limits)
	require.Equal(t, []float32{0.12, -0.5, 1.2e-05, 100, 7}, value.Query)
	require.Equal(t, "embeddings1 cosine(>= 0.05, < 0.3) [0.12, -0.5, 1.2e-05, 100, 7]", c.String())

	again, err := Parse(c.String())
	require.NoError(t, err)
	require.Equal(t, f.Root, again.Root)
}

// only AND and OR are reserved
func TestParse_KeywordAsFieldName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"not", "present", "includes", "starts", "ends", "contains", "true", "false", "within", "hours", "minutes", "seconds",
		"cosine", "euclidean",
	} {
		for _, suffix := range []string{
			` = true`, ` present`, ` not present`, ` contains "a"`, ` not within 2 hours`, `.` + name + ` > 1`, `[0].` + name + ` != false`,
			`[].` + name + ` includes 1`, ` cosine(< 0.3) [1]`,
		} {
			for _, format := range []string{"%s", "(%s) OR a = 1", "a = 1 AND %s"} {
				unquoted, err := Parse(fmt.Sprintf(format, name+suffix))
				require.NoError(t, err, name+suffix)

				quoted, err := Parse(fmt.Sprintf(format, strings.ReplaceAll(`"`+name+`"`+suffix, `.`+name, `."`+name+`"`)))
				require.NoError(t, err, name+suffix)
				require.Equal(t, quoted.Root, unquoted.Root, name+suffix)
			}
		}
	}

	for expr, expected := range map[string]string{
		`AND = 1`:          `needs quotes, like "AND"`,
		`a.OR = 1`:         `needs quotes, like "OR"`,
		`a = 1 AND AND b`:  `needs quotes, like "AND"`,
		`not name present`: "after the field path",
		`a = 1 AND not b`:  "after the field path",
		`not`:              "expected an operator",
		`a = present`:      "expected value",
		`name not not`:     "may only precede",
	} {
		assertErrorContains(t, expr, expected)
	}
}

// the metrics are not reserved
func TestParse_VectorMetricAsFieldName(t *testing.T) {
	t.Parallel()

	for _, expr := range []string{
		`cosine = 1`,
		`euclidean present AND cosine.euclidean > 5`,
		`cosine cosine(< 0.3) [1]`,
		`a.euclidean euclidean(< 0.3) [1]`,
	} {
		_, err := Parse(expr)
		require.NoError(t, err, expr)
	}
}

func TestParse_Exponent(t *testing.T) {
	t.Parallel()

	for expr, want := range map[string]float64{`a = 1e3`: 1000, `a = -1.5E-2`: -0.015, `a = 2e+1`: 20} {
		f, err := Parse(expr)
		require.NoError(t, err, expr)
		require.InDelta(t, want, f.Root.Conditions[0].Value, 0, expr)
	}
	for _, expr := range []string{`a = 1e`, `a = 1e+`, `a = 1ex`, `a = 1e400`, `a[1e0] = 1`} {
		_, err := Parse(expr)
		require.Error(t, err, expr)
	}
}

func TestParse_VectorInvalid(t *testing.T) {
	t.Parallel()

	const q = `[0.12, -0.5]`
	tests := map[string]string{
		`v cosine ` + q:                "cosine needs a limit before the query vector",
		`v cosine() ` + q:              "the limit of cosine is empty",
		`v cosine(0.3) ` + q:           "expected <, <=, > or >= here",
		`v cosine(= 0.3) ` + q:         "= can't be used for a distance",
		`v euclidean(!= 0.3) ` + q:     "!= can't be used for a distance",
		`v cosine(< "a") ` + q:         "expected a number after <",
		`v cosine(< 0.3)`:              "cosine needs a query vector after its limit",
		`v cosine(< 0.3`:               "expected ) here",
		`v cosine(< 0.3,) ` + q:        "expected <, <=, > or >= here",
		`v not cosine(< 0.3) ` + q:     "use a lower limit, like cosine(>= 0.3)",
		`v cosine(< 0.3, < 0.5) ` + q:  "there are two upper limits, < 0.3 and < 0.5",
		`v cosine(> 0.3, >= 0.5) ` + q: "there are two lower limits",
		`v cosine(> 1, < 2, < 1) ` + q: "there are two upper limits",
		`v cosine(> 0.3, < 0.05) ` + q: "no distance is both > 0.3 and < 0.05",
		`v cosine(< 0.3, >= 0.3) ` + q: "no distance is both >= 0.3 and < 0.3",
		`v cosine(< 0) ` + q:           "< 0 can never match",
		`v cosine(<= -1) ` + q:         "can never match",
		`v cosine(> 2) ` + q:           "can never match",
		`v cosine(>= 2.1) ` + q:        "can never match",
		`v euclidean(< 0) ` + q:        "can never match",
		`v cosine(<= 2) ` + q:          "<= 2 always matches",
		`v cosine(>= 0) ` + q:          "always matches",
		`v cosine(> 0.3, < 2.1) ` + q:  "< 2.1 always matches",
		`v euclidean(>= 0) ` + q:       "always matches",
		`v euclidean(> -1) ` + q:       "always matches",
		`a[0].v cosine(< 0.3) ` + q:    "is inside an array, where a vector never is",
		`a[].v cosine(< 0.3) ` + q:     "is inside an array, where a vector never is",
		`v cosine(< 0.3) []`:           "the query vector is empty",
		`v cosine(< 0.3) [1,]`:         "expected a number of the query vector here",
		`v cosine(< 0.3) ["a"]`:        "expected a number of the query vector here",
		`v cosine(< 0.3) [1 2]`:        `expected "," or "]"`,
		`v cosine(< 0.3) [1`:           `expected "," or "]"`,
		`v cosine(< 0.3) [1e39]`:       "the number 1e39 is too large for a float32",
		`v cosine(< 0.3) [0, -0]`:      "the query vector has only zeros",
		`v cosine(< 0.3) [1e-60]`:      "the query vector has only zeros",
		`v dot(< 0.3) [1]`:             "expected an operator",
		`v euclidean(< 1) [1` + strings.Repeat(",1", vector.MaxDimensions) + `]`: "the query vector has more than 4096 numbers",
	}
	for expr, want := range tests {
		_, err := Parse(expr)
		require.ErrorContains(t, err, want, expr)
		require.Less(t, len(err.Error()), 600)
	}

	for _, expr := range []string{
		`v cosine(<= 0) [1]`,
		`v cosine(>= 2) [1]`,
		`v cosine(>= 0.3, <= 0.3) [1]`,
		`v euclidean(< 100) [0, 0]`,
		`v euclidean(> 5) [1` + strings.Repeat(",1", vector.MaxDimensions-1) + `]`,
	} {
		_, err := Parse(expr)
		require.NoError(t, err, expr)
	}
}

func TestParse_LongLineShowsPartAroundError(t *testing.T) {
	t.Parallel()

	_, err := Parse(`v cosine(< 0.3) [` + strings.Repeat("0.5, ", 500) + `x, ` + strings.Repeat("0.5, ", 500) + `1]`)
	require.EqualError(t, err, `expected a number of the query vector here, but found "x"

    …`+strings.Repeat("0.5, ", 12)+`x, `+strings.Repeat("0.5, ", 7)+`0.…
    `+strings.Repeat(" ", 61)+`^`)
}

func TestValidate_Vectors(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		`v cosine(< 0.3) [1, 2] AND v cosine(< 0.3) [1, 2, 3]`:            "a vector has only one length",
		`v cosine(< 0.1) [1, 2] AND v cosine(> 0.5) [1, 2]`:               "can never all be true at once",
		`v cosine(< 0.3) [1, 2] AND v cosine(< 0.5) [1, 2]`:               "redundant condition",
		`v cosine(< 0.3) [1, 2] AND v cosine(< 0.5) [1.0, 2.00000000001]`: "redundant condition",
		`v euclidean(< 0.3) [0, 2] AND v euclidean(< 0.5) [-0, 2]`:        "redundant condition",
		`v cosine(< 0.3) [1, 2] OR v cosine(< 0.5) [1, 2]`:                "redundant condition",
		`v cosine(< 0.3) [1, 2] OR v cosine(< 0.3) [1, 2]`:                "duplicate condition",
		`v not present AND v cosine(< 0.3) [1, 2]`:                        "contradiction",
		`v present AND v cosine(< 0.3) [1, 2]`:                            "redundant condition",
		`v present OR v cosine(< 0.3) [1, 2]`:                             "redundant condition",
		`v = "abc" AND v cosine(< 0.3) [1, 2]`:                            "contradiction",
		`v.x = 1 AND v cosine(< 0.3) [1, 2]`:                              "contradiction",
		`v = 1 AND (v cosine(< 0.3) [1, 2] OR a = 1)`:                     "never matches",
		`v cosine(< 0.3) [1, 2] AND (v cosine(> 0.5) [1, 2] OR v = 1)`:    "contradiction",
	}
	for expr, want := range tests {
		_, err := Parse(expr)
		require.ErrorContains(t, err, want, expr)
	}

	for _, expr := range []string{
		`v cosine(< 0.3) [1, 2] OR v cosine(< 0.3) [1, 2, 3]`,
		`v cosine(< 0.3) [1, 2] AND v cosine(< 0.5) [1, 3]`,
		`v cosine(< 0.3) [1, 2] AND v euclidean(< 0.5) [1, 2]`,
		`v cosine(< 0.3) [1, 2] AND v cosine(> 0.1) [1, 2]`,
		`v cosine(< 0.3) [1, 2] OR v cosine(>= 0.3) [1, 2]`,
		`v cosine(< 0.3) [1, 2] AND w cosine(< 0.3) [1, 2]`,
		`v cosine(< 0.3) [1, 2] AND v includes 1`,
		`v cosine(< 0.3) [1, 2] AND v[0] > 5`,
		`v not present OR v cosine(< 0.3) [1, 2]`,
	} {
		_, err := Parse(expr)
		require.NoError(t, err, expr)
	}
}

func TestVector_ApplyAndExplain(t *testing.T) {
	t.Parallel()

	doc := `{"v":[1,2],"plain":[1,2],"text":"abc","p":{"v":[1,2]},"zero":[0,0],"huge":[1,2],"three":[1,2,3]}`
	vectors := testVectors{
		"v":     {Dimensions: 2, Distance: 0.25000001},
		"p.v":   {Dimensions: 2, Distance: 0.75},
		"zero":  {Dimensions: 2, Distance: math.NaN(), OnlyZeros: true},
		"huge":  {Dimensions: 2, Distance: math.NaN()},
		"three": {Dimensions: 3, Distance: 0.1},
	}

	tests := []struct {
		expr  string
		want  bool
		props []string
	}{
		{`v cosine(< 0.3) [1, 2]`, true, []string{"PASS", "Actual: 0.25"}},
		{`v cosine(> 0.2, < 0.3) [1, 2]`, true, []string{"PASS", "Actual: 0.25"}},
		{`v cosine(< 0.2, > 0.1) [1, 2]`, false, []string{"FAIL", "Expected: cosine > 0.1 and < 0.2", "Actual: 0.25"}},
		// 0.25 would not explain it
		{`v cosine(<= 0.25) [1, 2]`, false, []string{"FAIL", "Expected: cosine <= 0.25", "Actual: 0.25000001"}},
		{`v cosine(> 0.25) [1, 2]`, true, []string{"PASS", "Actual: 0.25000001"}},
		{`p.v euclidean(>= 0.8) [1, 2]`, false, []string{"FAIL", "Expected: euclidean >= 0.8", "Actual: 0.75"}},
		{`x cosine(< 0.3) [1, 2]`, false, []string{"FAIL", "Expected: cosine < 0.3", "Actual: <missing>"}},
		{`text cosine(< 0.3) [1, 2]`, false, []string{"FAIL", "Expected: cosine < 0.3", "Actual: abc"}},
		{`plain cosine(< 0.3) [1, 2]`, false, []string{"FAIL", "Expected: cosine < 0.3", "Actual: not a vector, it was written without the marker"}},
		{`three cosine(< 0.3) [1, 2]`, false, []string{"FAIL", "Expected: cosine < 0.3", "Actual: a vector of 3 numbers, the query has 2"}},
		{`zero cosine(>= 0.3) [1, 2]`, false, []string{"FAIL", "Expected: cosine >= 0.3", "Actual: a vector of only zeros, which has no direction"}},
		{`huge cosine(>= 0.3) [1, 2]`, false, []string{"FAIL", "Expected: cosine >= 0.3", "Actual: a vector with numbers that are too large or too small to compare"}},
	}
	for _, tt := range tests {
		f, err := Parse(tt.expr)
		require.NoError(t, err, tt.expr)
		cf := Compile(*f)
		ctx := EvalContext{Now: time.Now(), Vectors: vectors}
		require.Equal(t, tt.want, cf.Apply(gjson.Parse(doc), ctx), tt.expr)
		pass, trace := cf.ApplyExplain(gjson.Parse(doc), ctx)
		require.Equal(t, tt.want, pass, tt.expr)
		require.Equal(t, tt.props, trace.Children[0].Props, tt.expr)

		require.False(t, cf.Apply(gjson.Parse(doc), EvalContext{}), tt.expr)
	}
}

// the conditions on the document share the work for a prefix, the ones on vectors cannot
func TestVector_ApplyWithOtherConditions(t *testing.T) {
	t.Parallel()

	doc := gjson.Parse(`{"a":{"b":{"v":[1],"n":5,"s":"x"}},"t":1}`)
	ctx := EvalContext{Vectors: testVectors{"a.b.v": {Dimensions: 1, Distance: 0.5}}}
	for expr, want := range map[string]bool{
		`a.b.n = 5 AND a.b.v cosine(< 0.6) [1] AND a.b.s = "x"`:    true,
		`a.b.n = 5 AND a.b.v cosine(< 0.4) [1] AND a.b.s = "x"`:    false,
		`a.b.n = 6 AND a.b.v cosine(< 0.6) [1] AND a.b.s = "x"`:    false,
		`a.b.n = 6 OR a.b.v cosine(< 0.6) [1] OR a.b.s = "y"`:      true,
		`t = 2 OR (a.b.v cosine(< 0.6) [1] AND a.b.n present)`:     true,
		`t = 1 AND (a.b.v cosine(> 0.6) [1] OR a.b.n not present)`: false,
	} {
		f, err := Parse(expr)
		require.NoError(t, err, expr)
		cf := Compile(*f)
		require.Equal(t, want, cf.Apply(doc, ctx), expr)
		pass, _ := cf.ApplyExplain(doc, ctx)
		require.Equal(t, want, pass, expr)
	}
}

func TestVectorValue_String(t *testing.T) {
	t.Parallel()

	query := make([]float32, 768)
	query[0], query[1], query[2] = 0.12, -0.5, 0.33
	f, err := Parse(`v cosine(< 0.3) ` + FormatVector(query))
	require.NoError(t, err)
	require.Equal(t, "v cosine(< 0.3) [0.12, -0.5, 0.33, … 765 more]", f.Root.Conditions[0].String())

	f, err = Parse(`v cosine(< 0.3) ` + FormatVector(query[:8]))
	require.NoError(t, err)
	require.Equal(t, "v cosine(< 0.3) [0.12, -0.5, 0.33, 0, 0, 0, 0, 0]", f.Root.Conditions[0].String())
}

func TestFormatVector(t *testing.T) {
	t.Parallel()

	query := []float32{0.1, -3, 1e-30, math.MaxFloat32, math.SmallestNonzeroFloat32, 16777216}
	f, err := Parse(`v euclidean(< 0.3) ` + FormatVector(query))
	require.NoError(t, err)
	value, ok := f.Root.Conditions[0].Value.(VectorValue)
	require.True(t, ok)
	require.Equal(t, query, value.Query)
}

func TestCompiledFilter_RequiredVectors(t *testing.T) {
	t.Parallel()

	tests := map[string][]string{
		`a = 1`:                                      nil,
		`v cosine(< 0.3) [1]`:                        {"v"},
		`a = 1 AND "x y".v cosine(< 0.3) [1]`:        {`"x y".v`},
		`a = 1 OR v cosine(< 0.3) [1]`:               nil,
		`v cosine(< 0.3) [1] OR w cosine(< 0.3) [1]`: {"v", "w"},
		`(v cosine(< 0.3) [1] AND a = 1) OR (b = 1 AND w cosine(< 0.3) [1])`:              {"v", "w"},
		`(v cosine(< 0.3) [1] AND a = 1) OR b = 1`:                                        nil,
		`(v cosine(< 0.3) [1] OR w cosine(< 0.3) [1]) AND x cosine(< 0.3) [1]`:            {"x"},
		`(v cosine(< 0.3) [1] OR a = 1) AND (w cosine(< 0.3) [1] OR x cosine(< 0.3) [1])`: {"w", "x"},
	}
	for expr, want := range tests {
		f, err := Parse(expr)
		require.NoError(t, err, expr)
		cf := Compile(*f)
		var got []string
		for _, c := range cf.RequiredVectors() {
			got = append(got, c.Path)
		}
		require.Equal(t, want, got, expr)
		require.Len(t, cf.VectorConditions(), strings.Count(expr, "cosine"), expr)
	}
}
