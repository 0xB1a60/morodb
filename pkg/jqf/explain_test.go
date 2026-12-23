package jqf

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// helpers

func mustExplain(t *testing.T, expr string, jsonDoc string) (bool, Trace) {
	t.Helper()
	f := mustParse(t, expr)
	cf := Compile(f)
	return cf.ApplyExplain(gjson.Parse(jsonDoc), EvalContext{Now: time.Now()})
}

// Compile/ApplyExplain wiring

func TestCompileExplainFalseStillWorks(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "age > 30")
	cf := Compile(f)
	require.NotNil(t, cf)
	require.True(t, cf.Apply(gjson.Parse(`{"age":31}`), EvalContext{Now: time.Now()}), "expected match")
}

func TestApplyExplainReturnsResultMatchingApply(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `age > 30`)
	cfApply := Compile(f)
	cfExplain := Compile(f)
	root := gjson.Parse(`{"age":31}`)
	got := cfApply.Apply(root, EvalContext{Now: time.Now()})
	gotExplain, trace := cfExplain.ApplyExplain(root, EvalContext{Now: time.Now()})
	require.Equal(t, got, gotExplain)
	require.Equal(t, got, trace.Pass)
}

func TestApplyExplainReusableAcrossDocuments(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `status = "active"`)
	cf := Compile(f)

	pass1, _ := cf.ApplyExplain(gjson.Parse(`{"status":"active"}`), EvalContext{Now: time.Now()})
	require.True(t, pass1, "expected first document to match")

	pass2, _ := cf.ApplyExplain(gjson.Parse(`{"status":"inactive"}`), EvalContext{Now: time.Now()})
	require.False(t, pass2, "expected second document to not match")

	pass1Again, _ := cf.ApplyExplain(gjson.Parse(`{"status":"active"}`), EvalContext{Now: time.Now()})
	require.True(t, pass1Again, "expected third (repeat of first) document to still match")
}

// Trace structure — single condition

func TestTraceSingleConditionPass(t *testing.T) {
	t.Parallel()

	pass, trace := mustExplain(t, `age > 30`, `{"age":31}`)
	require.True(t, pass, "expected match")
	require.True(t, trace.Pass)
	require.Equal(t, "AND", trace.Label)
	require.Len(t, trace.Children, 1, "expected exactly one leaf child")
	leaf := trace.Children[0]
	require.Equal(t, `Filter: age > 30`, leaf.Label)
	require.Equal(t, []string{"PASS"}, leaf.Props)
	require.Empty(t, leaf.Children, "expected a leaf condition trace to have no children")
}

func TestTraceSingleConditionFailHasExpectedActual(t *testing.T) {
	t.Parallel()

	pass, trace := mustExplain(t, `status = "active"`, `{"status":"archived"}`)
	require.False(t, pass, "expected no match")
	require.False(t, trace.Pass)
	require.Len(t, trace.Children, 1, "expected one leaf child under the AND wrapper")
	leaf := trace.Children[0]
	joined := strings.Join(leaf.Props, "\n")
	require.Contains(t, joined, "FAIL")
	require.Contains(t, joined, "Expected:")
	require.Contains(t, joined, "active")
	require.Contains(t, joined, "Actual:")
	require.Contains(t, joined, "archived")
}

func TestTracePresentHasNoExpectedActual(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `profile.avatar present`, `{}`)
	for _, p := range trace.Props {
		require.False(t, strings.HasPrefix(p, "Expected:"), "present/not_present should have no Expected/Actual lines, got %v", trace.Props)
		require.False(t, strings.HasPrefix(p, "Actual:"), "present/not_present should have no Expected/Actual lines, got %v", trace.Props)
	}
}

// Trace structure — AND/OR groups

func TestTraceAndGroupHasOneChildPerCondition(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t,
		`age >= 18 AND status = "active" AND active = true`,
		`{"age":30,"status":"active","active":true}`)
	require.Equal(t, "AND", trace.Label)
	require.Len(t, trace.Children, 3)
	for _, child := range trace.Children {
		require.True(t, child.Pass, "expected child %q to pass", child.Label)
	}
	require.True(t, trace.Pass, "expected overall AND to pass")
}

func TestTraceAndGroupRecordsEveryConditionEvenAfterAFailure(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t,
		`age >= 18 AND status = "active" AND active = true`,
		`{"age":10,"status":"active","active":true}`)
	require.False(t, trace.Pass, "expected overall AND to fail")
	require.Len(t, trace.Children, 3, "expected all 3 conditions to still be recorded even though the first fails")
	require.False(t, trace.Children[0].Pass, "expected first child (age >= 18) to fail")
	require.True(t, trace.Children[1].Pass, "expected remaining children to still be evaluated and recorded as passing")
	require.True(t, trace.Children[2].Pass, "expected remaining children to still be evaluated and recorded as passing")
}

func TestTraceOrGroupPassesIfAnyChildPasses(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t,
		`status = "active" OR status = "pending"`,
		`{"status":"pending"}`)
	require.Equal(t, "OR", trace.Label)
	require.True(t, trace.Pass, "expected OR to pass")
	require.Len(t, trace.Children, 2)
	require.False(t, trace.Children[0].Pass, "expected first OR branch (active) to fail")
	require.True(t, trace.Children[1].Pass, "expected second OR branch (pending) to pass")
}

func TestTraceNestedGroupsProduceNestedTrace(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t,
		`(status = "active" OR status = "pending") AND age > 18`,
		`{"status":"deleted","age":25}`)
	require.Equal(t, "AND", trace.Label, "top-level trace.Label")
	require.Len(t, trace.Children, 2, "expected 2 top-level children (OR group, age condition)")

	var orChild, ageChild Trace
	for _, c := range trace.Children {
		if c.Label == "OR" {
			orChild = c
		} else {
			ageChild = c
		}
	}
	require.NotNil(t, orChild, "expected a nested OR group child")
	require.False(t, orChild.Pass, "expected nested OR group to fail (neither active nor pending)")
	require.Len(t, orChild.Children, 2, "expected the OR group to have 2 condition children")
	require.NotNil(t, ageChild)
	require.True(t, ageChild.Pass, "expected the age > 18 condition to pass")
	require.False(t, trace.Pass, "expected overall result to fail since the OR branch failed")
}

func TestTraceFlattenedAndChainHasNoIntermediateGroupNodes(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t,
		`active = true AND (x present AND y present) AND age > 18`,
		`{"active":true,"x":1,"y":2,"age":20}`)
	require.Len(t, trace.Children, 4, "expected 4 flat children from the flattened AND chain, got %+v", trace.Children)
	for _, c := range trace.Children {
		require.NotContains(t, []string{"AND", "OR"}, c.Label, "did not expect an intermediate group node in a flattened AND chain")
	}
}

// Fan-out trace behavior

func TestTraceFanOutPositiveFailureShowsSampleActual(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `orders[].price > 100`,
		`{"orders":[{"price":10},{"price":20}]}`)
	require.False(t, trace.Pass, "expected no match")
	leaf := trace.Children[0]
	joined := strings.Join(leaf.Props, "\n")
	require.Contains(t, joined, "Expected:")
	require.Contains(t, joined, "Actual:")
}

func TestTraceFanOutPositiveStartsFailureShowsStartsWithExpected(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `orders[].name starts "Z"`,
		`{"orders":[{"name":"foo"},{"name":"bar"}]}`)
	require.False(t, trace.Pass, "expected no match")
	leaf := trace.Children[0]
	joined := strings.Join(leaf.Props, "\n")
	require.Contains(t, joined, "Expected: starts with Z")
}

func TestTraceFanOutPositiveEndsFailureShowsEndsWithExpected(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `orders[].name ends "Z"`,
		`{"orders":[{"name":"foo"},{"name":"bar"}]}`)
	require.False(t, trace.Pass, "expected no match")
	leaf := trace.Children[0]
	joined := strings.Join(leaf.Props, "\n")
	require.Contains(t, joined, "Expected: ends with Z")
}

func TestTraceFanOutPositiveSuccessHasNoExpectedActual(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `orders[].price > 100`,
		`{"orders":[{"price":10},{"price":200}]}`)
	require.True(t, trace.Pass, "expected match")
	for _, p := range trace.Props {
		require.False(t, strings.HasPrefix(p, "Expected:"), "a passing condition should have no Expected/Actual lines, got %v", trace.Props)
		require.False(t, strings.HasPrefix(p, "Actual:"), "a passing condition should have no Expected/Actual lines, got %v", trace.Props)
	}
}

func TestTraceFanOutNegatedFailureHasNoMisleadingSingleActual(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `orders[].tags not includes "sale"`,
		`{"orders":[{"tags":["new"]},{"tags":["sale"]}]}`)
	require.False(t, trace.Pass, "expected no match: one element includes 'sale'")
	for _, p := range trace.Props {
		require.False(t, strings.HasPrefix(p, "Expected:"), "a failed negated fan-out condition should have no fabricated Expected/Actual, got %v", trace.Props)
		require.False(t, strings.HasPrefix(p, "Actual:"), "a failed negated fan-out condition should have no fabricated Expected/Actual, got %v", trace.Props)
	}
}

func TestTraceFanOutOverMissingArrayFieldFailsWithMissingActual(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `orders[].price > 100`, `{}`)
	require.False(t, trace.Pass, "expected no match: orders field is entirely missing")
	leaf := trace.Children[0]
	joined := strings.Join(leaf.Props, "\n")
	require.Contains(t, joined, "<missing>")
}

func TestTraceFanOutOverEmptyArrayFails(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `orders[].price > 100`, `{"orders":[]}`)
	require.False(t, trace.Pass, "expected no match over an empty fan-out array")
}

func TestTraceDoubleFanOutCrossProduct(t *testing.T) {
	t.Parallel()

	pass, trace := mustExplain(t,
		`orders[].items[].price > 100`,
		`{"orders":[{"items":[{"price":10}]},{"items":[{"price":200}]}]}`)
	require.True(t, pass, "expected match via second order's second item")
	require.True(t, trace.Pass, "expected trace.Pass to agree")
}

func TestEvalTerminateUnknownOperatorFails(t *testing.T) {
	t.Parallel()

	pass, expected, actual, hasEA := evalTerminate("bogus", "x", gjson.Parse(`"x"`), time.Now())
	require.False(t, pass)
	require.False(t, hasEA)
	require.Empty(t, expected)
	require.Empty(t, actual)
}

func TestExistsAlongFanOutWithoutFanOutFallsBackToLinearPath(t *testing.T) {
	t.Parallel()

	root := gjson.Parse(`{"a":{"b":"x"}}`)
	path := []PathSegment{{Key: "a"}, {Key: "b"}}

	pass, val, hasSample := existsAlongFanOut(path, "=", "x", root, time.Now())
	require.True(t, pass)
	require.True(t, hasSample)
	require.Equal(t, "x", val.String())

	pass, _, _ = existsAlongFanOut(path, "=", "y", root, time.Now())
	require.False(t, pass)
}

// Expected is rendered as `= "<value>"` and Actual as the bare value, so the long-string diff compares
// them from index 0 and highlights the '=' instead of the rune where the values differ
func TestTraceLongStringDiffHighlightsDifferingRune(t *testing.T) {
	t.Parallel()

	prefix := strings.Repeat("a", 30)
	_, trace := mustExplain(t, `name = "`+prefix+`b"`, `{"name":"`+prefix+`c"}`)
	require.False(t, trace.Pass)
	leaf := trace.Children[0]
	joined := strings.Join(leaf.Props, "\n")
	require.Contains(t, joined, ansiGreen+"b"+ansiReset)
	require.Contains(t, joined, ansiRed+"c"+ansiReset)
}
