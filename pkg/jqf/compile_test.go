package jqf

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

var testNow = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

// buildGjsonPath / compileLinearPath on an empty segment slice

func TestBuildGjsonPathEmptySegments(t *testing.T) {
	t.Parallel()

	require.Empty(t, buildGjsonPath(nil))
	require.Empty(t, buildGjsonPath([]PathSegment{}))
}

func TestCompileLinearPathEmptySegmentsResolvesToRoot(t *testing.T) {
	t.Parallel()

	resolve := compileLinearPath(nil)
	root := gjson.Parse(`{"a":1}`)
	got := resolve(root)
	require.Equal(t, root.Raw, got.Raw, "compileLinearPath(nil) did not resolve to root")
}

func TestBuildGjsonPathWithNegativeIndexSegment(t *testing.T) {
	t.Parallel()

	idx := -1
	segs := []PathSegment{{Key: "orders"}, {Index: &idx}}
	got := buildGjsonPath(segs)
	require.Equal(t, "orders.-1", got)
}

// compileExistsWalker: trailing bare fan-out (parser-rejected)

func TestCompileExistsWalkerTrailingFanOutEmptyDocArray(t *testing.T) {
	t.Parallel()

	path := []PathSegment{{Key: "orders"}, {FanOut: true}}
	terminate := func(val gjson.Result, _ time.Time) bool { return val.Type == gjson.Number && val.Num > 0 }
	walker := compileExistsWalker(path, terminate)

	require.True(t, walker(gjson.Parse(`{"orders":[1,2,3]}`), testNow), "expected true: some element > 0")
	require.False(t, walker(gjson.Parse(`{"orders":[0,0,0]}`), testNow), "expected false: no element > 0")
	require.False(t, walker(gjson.Parse(`{"orders":[]}`), testNow), "expected false on empty array")
	require.False(t, walker(gjson.Parse(`{}`), testNow), "expected false on missing field")
}

func TestCompileExistsWalkerTrailingFanOutNonArrayField(t *testing.T) {
	t.Parallel()

	path := []PathSegment{{Key: "orders"}, {FanOut: true}}
	terminate := func(val gjson.Result, _ time.Time) bool { return val.Exists() }
	walker := compileExistsWalker(path, terminate)
	require.False(t, walker(gjson.Parse(`{"orders":"not an array"}`), testNow), "expected false: orders is not an array")
}

// compileExistsWalker: degenerate path with no fan-out (unreachable in practice, but must not panic)

func TestCompileExistsWalkerNoFanOutFallback(t *testing.T) {
	t.Parallel()

	path := []PathSegment{{Key: "age"}}
	terminate := func(val gjson.Result, _ time.Time) bool { return val.Type == gjson.Number && val.Num > 18 }
	walker := compileExistsWalker(path, terminate)

	require.True(t, walker(gjson.Parse(`{"age":20}`), testNow))
	require.False(t, walker(gjson.Parse(`{"age":10}`), testNow))
}

// compileEquality: a Value type the parser never produces must fail closed rather than panic, both for "=" and "!=".

func TestCompileEqualityUnexpectedValueType(t *testing.T) {
	t.Parallel()

	eqFn := compileEquality(42, false)
	require.False(t, eqFn(gjson.Parse(`{"a":42}`).Get("a"), testNow), "expected false: unexpected value type never matches '='")
	require.False(t, eqFn(gjson.Result{}, testNow), "expected false for a non-existent value with an unexpected want type")
}

func TestCompileEqualityUnexpectedValueTypeNegated(t *testing.T) {
	t.Parallel()

	neqFn := compileEquality(42, true)
	val := gjson.Parse(`{"a":1}`).Get("a")
	require.True(t, neqFn(val, testNow), "expected true: a present value can never equal an uncomparable want, so != is true")
	require.False(t, neqFn(gjson.Result{}, testNow), "expected false: a missing value is always false regardless of negate")
}

// compileOrderingComparison: a want type the parser never produces for >, <, >=, <= must fail closed for every operator variant.

func TestCompileOrderingComparisonUnexpectedWantType(t *testing.T) {
	t.Parallel()

	for _, op := range []string{">", "<", ">=", "<=", "unknown_op"} {
		fn := compileOrderingComparison(op, "not a number or date")
		require.False(t, fn(gjson.Parse(`{"a":100}`).Get("a"), testNow), "compileOrderingComparison(%q, non-numeric/date) should always be false", op)
	}
}

func TestCompileNumericComparisonDefaultOperatorIsLte(t *testing.T) {
	t.Parallel()

	fn := compileNumericComparison("<=", 10.0)
	require.True(t, fn(gjson.Parse(`{"a":10}`).Get("a"), testNow), "expected 10 <= 10 to be true")
	require.False(t, fn(gjson.Parse(`{"a":11}`).Get("a"), testNow), "expected 11 <= 10 to be false")
}

// compileStringPattern: a non-string want must fail closed.

func TestCompileStringPatternNonStringWant(t *testing.T) {
	t.Parallel()

	fn := compileStringPattern(stringsHasPrefixForTest, 123.0, false)
	require.False(t, fn(gjson.Parse(`{"a":"abc"}`).Get("a")), "compileStringPattern with non-string want should always be false")
}

func stringsHasPrefixForTest(s, prefix string) bool {
	if len(prefix) > len(s) {
		return false
	}
	return s[:len(prefix)] == prefix
}

// resolvePositiveOp: identity fallback for an op with no "not_" mapping

func TestResolvePositiveOpKnownMappings(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"not_present":  "present",
		"not_includes": "includes",
		"not_starts":   "starts",
		"not_ends":     "ends",
		"not_contains": "contains",
		"not_within":   "within",
	}
	for in, want := range cases {
		require.Equal(t, want, resolvePositiveOp(in))
	}
}

func TestCompileEqualityBoolNegated(t *testing.T) {
	t.Parallel()

	neqFn := compileEquality(true, true)
	require.True(t, neqFn(gjson.Parse(`{"a":false}`).Get("a"), testNow), "false != true should be true")
	require.False(t, neqFn(gjson.Parse(`{"a":true}`).Get("a"), testNow), "true != true should be false")
	require.False(t, neqFn(gjson.Result{}, testNow), "a missing value should be false for != regardless of negate")
}

func TestResolvePositiveOpIdentityFallback(t *testing.T) {
	t.Parallel()

	for _, op := range []string{"=", "!=", ">", "<", ">=", "<=", "includes", "present", "starts", "within", "unknown"} {
		require.Equal(t, op, resolvePositiveOp(op))
	}
}

// compileIncludes: a Value type the parser never produces for includes must fail closed for both includes and not_includes.

func TestCompileIncludesUnexpectedElementWantType(t *testing.T) {
	t.Parallel()

	fn := compileIncludes(42, false)
	require.False(t, fn(gjson.Parse(`{"a":[42,1,2]}`).Get("a"), testNow), "an unexpected want type should never be found in the array")
}

func TestCompileIncludesUnexpectedElementWantTypeNegated(t *testing.T) {
	t.Parallel()

	fn := compileIncludes(42, true)
	require.True(t, fn(gjson.Parse(`{"a":[42,1,2]}`).Get("a"), testNow), "not_includes with an uncomparable want should be true over a non-empty array")
	require.True(t, fn(gjson.Parse(`{"a":[]}`).Get("a"), testNow), "not_includes over an empty array is true regardless of want type")
}

// compileIncludes: a DateValue want against an array element that exists but isn't itself a valid date

func TestCompileIncludesDateValueAgainstNonDateElement(t *testing.T) {
	t.Parallel()

	want := mustDate(t, "2025-01-01")
	fn := compileIncludes(want, false)
	require.False(t, fn(gjson.Parse(`{"a":["not a date","also not a date"]}`).Get("a"), testNow),
		"a DateValue want should never match an array element that isn't itself a valid date")
}

// compileWithin: a non-WithinValue want must fail closed.

func TestCompileWithinUnexpectedWantType(t *testing.T) {
	t.Parallel()

	fn := compileWithin("not a WithinValue", false)
	require.False(t, fn(gjson.Parse(`{"a":"2025-01-01T00:00:00Z"}`).Get("a"), testNow),
		"compileWithin with a non-WithinValue want should always be false")
}

func TestCompileWithinUnexpectedWantTypeNegated(t *testing.T) {
	t.Parallel()

	fn := compileWithin("not a WithinValue", true)
	require.False(t, fn(gjson.Parse(`{"a":"2025-01-01T00:00:00Z"}`).Get("a"), testNow),
		"not_within with a non-WithinValue want should also fail closed (alwaysFalseNow ignores negate)")
}

// compileOrderingComparison: a want type that is neither float64 nor DateValue must fail closed for every operator variant.

func TestCompileOrderingComparisonUnexpectedWantTypeDefensive(t *testing.T) {
	t.Parallel()

	for _, op := range []string{">", "<", ">=", "<=", "unknown_op"} {
		fn := compileOrderingComparison(op, true)
		require.False(t, fn(gjson.Parse(`{"a":100}`).Get("a"), testNow), "compileOrderingComparison(%q, bool) should always be false", op)
	}
}

// compileConditionGroup shared-prefix bucketing optimization

func mustParseBucket(t *testing.T, expr string) CompiledFilter {
	t.Helper()
	f, err := Parse(expr)
	require.NoError(t, err, "Parse(%q) failed", expr)
	return Compile(*f)
}

func TestSharedPrefixBucket_AllMatch(t *testing.T) {
	t.Parallel()

	cf := mustParseBucket(t, `user.profile.name = "Alice" AND user.profile.age > 18 AND user.profile.active = true`)
	doc := gjson.Parse(`{"user":{"profile":{"name":"Alice","age":30,"active":true}}}`)
	require.True(t, cf.Apply(doc, EvalContext{Now: time.Now()}), "expected match")
}

func TestSharedPrefixBucket_OneFails(t *testing.T) {
	t.Parallel()

	cf := mustParseBucket(t, `user.profile.name = "Alice" AND user.profile.age > 18 AND user.profile.active = true`)
	doc := gjson.Parse(`{"user":{"profile":{"name":"Alice","age":10,"active":true}}}`)
	require.False(t, cf.Apply(doc, EvalContext{Now: time.Now()}), "expected no match: age condition fails")
}

func TestSharedPrefixBucket_PrefixMissing(t *testing.T) {
	t.Parallel()

	cf := mustParseBucket(t, `user.profile.name = "Alice" AND user.profile.age > 18`)
	doc := gjson.Parse(`{"other":"data"}`)
	require.False(t, cf.Apply(doc, EvalContext{Now: time.Now()}), "expected no match: prefix object doesn't exist")
}

func TestSharedPrefixBucket_PrefixMissing_NotPresent(t *testing.T) {
	t.Parallel()

	cf := mustParseBucket(t, `user.profile.name not present AND user.profile.age not present`)
	doc := gjson.Parse(`{"other":"data"}`)
	require.True(t, cf.Apply(doc, EvalContext{Now: time.Now()}), "expected match: both fields genuinely absent because the whole prefix is absent")
}

func TestSharedPrefixBucket_PrefixIsScalar(t *testing.T) {
	t.Parallel()

	cf := mustParseBucket(t, `user.profile.name = "Alice" AND user.profile.age > 18`)
	doc := gjson.Parse(`{"user":{"profile":"not an object"}}`)
	require.False(t, cf.Apply(doc, EvalContext{Now: time.Now()}), "expected no match: prefix resolves to a scalar, not an object")
}

func TestSharedPrefixBucket_ORLogic(t *testing.T) {
	t.Parallel()

	cf := mustParseBucket(t, `user.profile.city = "Paris" OR user.profile.city = "London" OR user.profile.city = "Berlin"`)
	doc := gjson.Parse(`{"user":{"profile":{"city":"London"}}}`)
	require.True(t, cf.Apply(doc, EvalContext{Now: time.Now()}), "expected match via second OR branch")

	doc2 := gjson.Parse(`{"user":{"profile":{"city":"Madrid"}}}`)
	require.False(t, cf.Apply(doc2, EvalContext{Now: time.Now()}), "expected no match: city not in any OR branch")
}

func TestSharedPrefixBucket_MixedWithSingles(t *testing.T) {
	t.Parallel()

	cf := mustParseBucket(t, `user.profile.name = "Alice" AND user.profile.age > 18 AND status = "active"`)
	doc := gjson.Parse(`{"user":{"profile":{"name":"Alice","age":30}},"status":"active"}`)
	require.True(t, cf.Apply(doc, EvalContext{Now: time.Now()}), "expected match")

	doc2 := gjson.Parse(`{"user":{"profile":{"name":"Alice","age":30}},"status":"inactive"}`)
	require.False(t, cf.Apply(doc2, EvalContext{Now: time.Now()}), "expected no match: singleton condition (status) fails")
}

func TestSharedPrefixBucket_TwoDistinctBuckets(t *testing.T) {
	t.Parallel()

	cf := mustParseBucket(t, `user.profile.name = "Alice" AND user.profile.age > 18 AND order.item.price > 10 AND order.item.qty > 1`)
	doc := gjson.Parse(`{
		"user": {"profile": {"name": "Alice", "age": 30}},
		"order": {"item": {"price": 25, "qty": 3}}
	}`)
	require.True(t, cf.Apply(doc, EvalContext{Now: time.Now()}), "expected match across both buckets")

	doc2 := gjson.Parse(`{
		"user": {"profile": {"name": "Alice", "age": 30}},
		"order": {"item": {"price": 25, "qty": 0}}
	}`)
	require.False(t, cf.Apply(doc2, EvalContext{Now: time.Now()}), "expected no match: second bucket's qty condition fails")
}

func TestSharedPrefixBucket_OneSegmentPrefixNotBucketed(t *testing.T) {
	t.Parallel()

	cf := mustParseBucket(t, `user.id = 1 AND user.profile.name = "Alice" AND user.profile.age > 18`)
	doc := gjson.Parse(`{"user":{"id":1,"profile":{"name":"Alice","age":30}}}`)
	require.True(t, cf.Apply(doc, EvalContext{Now: time.Now()}), "expected match")

	doc2 := gjson.Parse(`{"user":{"id":2,"profile":{"name":"Alice","age":30}}}`)
	require.False(t, cf.Apply(doc2, EvalContext{Now: time.Now()}), "expected no match: user.id differs")
}

func TestSharedPrefixBucket_SuffixContainsFanOut(t *testing.T) {
	t.Parallel()

	cf := mustParseBucket(t, `user.orders[].price > 100 AND user.orders[].tags includes "sale"`)
	doc := gjson.Parse(`{
		"user": {
			"orders": [
				{"price": 50, "tags": ["new"]},
				{"price": 150, "tags": ["sale"]}
			]
		}
	}`)
	require.True(t, cf.Apply(doc, EvalContext{Now: time.Now()}), "expected match: some order has price>100 (any) and some order includes 'sale' (any), independently")
}

func TestSharedPrefixBucket_IndexSegmentIsLinearPrefix(t *testing.T) {
	t.Parallel()

	cf := mustParseBucket(t, `orders[0].price > 10 AND orders[0].qty > 1`)
	doc := gjson.Parse(`{"orders":[{"price":20,"qty":2}]}`)
	require.True(t, cf.Apply(doc, EvalContext{Now: time.Now()}), "expected match: index-based prefix should bucket and resolve correctly")

	doc2 := gjson.Parse(`{"orders":[{"price":5,"qty":2}]}`)
	require.False(t, cf.Apply(doc2, EvalContext{Now: time.Now()}), "expected no match: price condition fails")
}

func TestHasLinearPrefixRejectsFanOut(t *testing.T) {
	t.Parallel()

	path := []PathSegment{{FanOut: true}, {Key: "price"}}
	require.False(t, hasLinearPrefix(path, 2), "a path starting with a fan-out must not be treated as a linear prefix")
}

func TestHasLinearPrefixAcceptsIndexAndKey(t *testing.T) {
	t.Parallel()

	idx := 0
	path := []PathSegment{{Key: "orders"}, {Index: &idx}, {Key: "price"}}
	require.True(t, hasLinearPrefix(path, 2), "Key followed by Index should count as a 2-segment linear prefix")
}

func TestHasLinearPrefixTooShort(t *testing.T) {
	t.Parallel()

	path := []PathSegment{{Key: "age"}}
	require.False(t, hasLinearPrefix(path, 2), "a 1-segment path cannot satisfy a 2-segment linear-prefix requirement")
}

func TestSharedPrefixDoesNotBypassValidation(t *testing.T) {
	t.Parallel()

	_, err := Parse(`user.profile.age > 30 AND user.profile.age < 10`)
	require.Error(t, err, "expected a contradiction error regardless of how compile.go later buckets the conditions")
}

func applyExpr(t *testing.T, expr, doc string) bool {
	t.Helper()
	f, err := Parse(expr)
	require.NoError(t, err, "Parse(%q) failed", expr)
	cf := Compile(*f)
	return cf.Apply(gjson.Parse(doc), EvalContext{Now: time.Now()})
}

func TestFanOutBucket_TwoPositiveIndependentAny(t *testing.T) {
	t.Parallel()

	// Different orders satisfy each condition; bucketed eval must still
	// treat them as independent "any" checks, not "same element for both".
	doc := `{"orders":[{"price":10,"tags":["new"]},{"price":200,"tags":["other"]},{"price":5,"tags":["sale"]}]}`
	require.True(t, applyExpr(t, `orders[].price > 100 AND orders[].tags includes "sale"`, doc),
		"expected match: price>100 satisfied by order[1], tags includes sale satisfied by order[2], independently")
}

func TestFanOutBucket_TwoPositiveOneFails(t *testing.T) {
	t.Parallel()

	doc := `{"orders":[{"price":10,"tags":["new"]},{"price":20,"tags":["other"]}]}`
	require.False(t, applyExpr(t, `orders[].price > 100 AND orders[].tags includes "sale"`, doc),
		"expected no match: neither condition satisfied by any order")
}

func TestFanOutBucket_NegatedMemberMixedWithPositive(t *testing.T) {
	t.Parallel()

	// not_includes "sale" must be false as soon as ANY element includes
	// "sale", scanning the whole array if needed; price>100 is independent.
	doc := `{"orders":[{"price":200,"tags":["sale"]},{"price":5,"tags":["x"]}]}`
	require.False(t, applyExpr(t, `orders[].price > 100 AND orders[].tags not includes "sale"`, doc),
		"expected no match: not_includes fails because order[0] includes sale")
}

func TestFanOutBucket_NegatedMemberPassesWhenNoElementMatches(t *testing.T) {
	t.Parallel()

	doc := `{"orders":[{"price":200,"tags":["x"]},{"price":5,"tags":["y"]}]}`
	require.True(t, applyExpr(t, `orders[].price > 100 AND orders[].tags not includes "sale"`, doc),
		"expected match: price>100 satisfied by order[0], no order includes sale")
}

func TestFanOutBucket_AllNegatedMembers(t *testing.T) {
	t.Parallel()

	doc := `{"orders":[{"price":10,"tags":["x"]},{"price":20,"tags":["y"]}]}`
	require.True(t, applyExpr(t, `orders[].deleted_at not present AND orders[].refunded not present`, doc),
		"expected match: neither field is present on any order")
	require.False(t, applyExpr(t, `orders[].price not present AND orders[].refunded not present`, doc),
		"expected no match: price IS present on every order, so not_present is false")
}

func TestFanOutBucket_ThreePositiveOR(t *testing.T) {
	t.Parallel()

	doc := `{"orders":[{"price":5,"tags":["x"],"qty":1}]}`
	require.True(t, applyExpr(t, `orders[].price > 100 OR orders[].tags includes "sale" OR orders[].qty > 0`, doc),
		"expected match via OR: qty>0 satisfied")
	require.False(t, applyExpr(t, `orders[].price > 100 OR orders[].tags includes "sale" OR orders[].qty > 10`, doc),
		"expected no match: none of the three OR branches satisfied")
}

func TestFanOutBucket_OREarlyExitOnFirstMatch(t *testing.T) {
	t.Parallel()

	// Regression guard: early-exit-on-decided must not skip evaluating
	// later elements for OTHER members once one member is satisfied under
	// OR — since OR as a whole is already true, this is fine, but make
	// sure the result is right regardless of which element trips first.
	doc := `{"orders":[{"price":200},{"price":1}]}`
	require.True(t, applyExpr(t, `orders[].price > 100 OR orders[].price < 0`, doc))
}

func TestFanOutBucket_MissingArrayField(t *testing.T) {
	t.Parallel()

	doc := `{}`
	require.False(t, applyExpr(t, `orders[].price > 100 AND orders[].tags includes "sale"`, doc),
		"expected no match: missing array makes every positive condition false")
	require.True(t, applyExpr(t, `orders[].price not present AND orders[].tags not includes "sale"`, doc),
		"expected match: missing array makes every negated condition true")
}

func TestFanOutBucket_NonArrayField(t *testing.T) {
	t.Parallel()

	doc := `{"orders":"not an array"}`
	require.False(t, applyExpr(t, `orders[].price > 100 AND orders[].tags includes "sale"`, doc))
	require.True(t, applyExpr(t, `orders[].price not present AND orders[].tags not includes "sale"`, doc))
}

func TestFanOutBucket_EmptyArray(t *testing.T) {
	t.Parallel()

	doc := `{"orders":[]}`
	require.False(t, applyExpr(t, `orders[].price > 100 AND orders[].tags includes "sale"`, doc))
	require.True(t, applyExpr(t, `orders[].price not present AND orders[].tags not includes "sale"`, doc))
}

func TestFanOutBucket_NestedPrefixBeforeFanOut(t *testing.T) {
	t.Parallel()

	doc := `{"user":{"orders":[{"price":200,"tags":["sale"]},{"price":1,"tags":["x"]}]}}`
	require.True(t, applyExpr(t, `user.orders[].price > 100 AND user.orders[].tags includes "sale"`, doc))
	require.False(t, applyExpr(t, `user.orders[].price > 1000 AND user.orders[].tags includes "sale"`, doc))
}

func TestFanOutBucket_LargeMemberCountAboveInlineThreshold(t *testing.T) {
	t.Parallel()

	// 9 conditions on the same fan-out array, exceeding the 8-member
	// inline-array fast path, to exercise the heap-slice fallback.
	expr := `orders[].a > 0 AND orders[].b > 0 AND orders[].c > 0 AND orders[].d > 0 AND ` +
		`orders[].e > 0 AND orders[].f > 0 AND orders[].g > 0 AND orders[].h > 0 AND orders[].i > 0`
	doc := `{"orders":[
		{"a":1,"b":1,"c":1,"d":1,"e":1,"f":1,"g":1,"h":1,"i":1}
	]}`
	require.True(t, applyExpr(t, expr, doc))

	docFail := `{"orders":[
		{"a":1,"b":1,"c":1,"d":1,"e":1,"f":1,"g":1,"h":1,"i":-1}
	]}`
	require.False(t, applyExpr(t, expr, docFail), "expected no match: condition on 'i' fails for the only element")
}

func TestFanOutBucket_SingleConditionNotBucketed(t *testing.T) {
	t.Parallel()

	// Only one condition on this fan-out prefix: bucketBySharedFanOutPrefix
	// should leave it as a single, not build a (wasted) one-member bucket.
	doc := `{"orders":[{"price":200}]}`
	require.True(t, applyExpr(t, `orders[].price > 100`, doc))
}

func TestFanOutBucket_MultiFanOutPathFallsBackToSingles(t *testing.T) {
	t.Parallel()

	// Two fan-outs in the suffix: bucketBySharedFanOutPrefix must decline
	// (fanOutPrefixKey returns ok=false) and leave these to the existing
	// compileExistsWalker cross-product handling.
	doc := `{"orders":[{"items":[{"price":200},{"price":1}]},{"items":[{"price":5}]}]}`
	require.True(t, applyExpr(t, `orders[].items[].price > 100 AND orders[].items[].tags not present`, doc),
		"expected match: cross-product semantics, price>100 satisfied by one item, tags absent on all items")
}

func TestFanOutBucket_DuplicateConditionRejectedByValidate(t *testing.T) {
	t.Parallel()

	_, err := Parse(`orders[].price > 100 AND orders[].price > 100`)
	require.Error(t, err, "expected duplicate-condition validation error regardless of fan-out bucketing")
}

// --- Benchmarks ------------------------------------------------------

// Realistic shared-fan-out-prefix scenarios: at least one member matches
// somewhere in the array (the common case for filters that are meant to
// select something), where bucketing's one-shared-walk benefit clearly
// outweighs the lost per-condition AND/OR short-circuit (see
// compileSharedFanOutBucket's doc comment for the full tradeoff).
func BenchmarkApply_SharedFanOutPrefix_2Conditions_Realistic(b *testing.B) {
	cf := mustCompile(b, `orders[].price > 100 AND orders[].tags includes "t3"`)
	benchApply(b, cf, docOrdersLarge())
}

func BenchmarkApply_SharedFanOutPrefix_3Conditions_Realistic(b *testing.B) {
	cf := mustCompile(b, `orders[].price > 100 AND orders[].price < 50000 AND orders[].tags includes "t3"`)
	benchApply(b, cf, docOrdersLarge())
}

// Pathological case: every member in the bucket matches nothing anywhere
// in the array, so the shared walk can't benefit from any early "found"
// decision and must fully scan for every member. Bucketing trades away
// the per-condition AND short-circuit an unbucketed compileAnd would get
// "for free" if a never-matching condition happened to be ordered early —
// see compileSharedFanOutBucket's doc comment. Cost still scales linearly
// (not quadratically) with member count; this benchmark exists to guard
// against any future change introducing worse-than-linear scaling here.
func BenchmarkApply_SharedFanOutPrefix_AllNeverMatch(b *testing.B) {
	cf := mustCompile(b, `orders[].tags includes "sale" AND orders[].tags includes "other"`)
	benchApply(b, cf, docOrdersLarge())
}

func BenchmarkApply_SharedFanOutPrefix_FiveNeverMatch(b *testing.B) {
	cf := mustCompile(b,
		`orders[].tags includes "sale" AND orders[].tags includes "other" AND `+
			`orders[].tags includes "x" AND orders[].tags includes "y" AND orders[].tags includes "z"`)
	benchApply(b, cf, docOrdersLarge())
}

func TestCompileTerminateUnknownOperatorPanics(t *testing.T) {
	t.Parallel()

	require.Panics(t, func() { compileTerminate("bogus", nil) })
}

// the shared-prefix bucket must not merge two different paths whose keys contain a NUL
func TestSharedPrefixBucket_KeyWithNULIsNotMerged(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "\"a\x00k:b\".c = 1 OR a.\"b\x00k:c\" = 2")
	cf := Compile(f)
	require.True(t, cf.Apply(gjson.Parse("{\"a\":{\"b\\u0000k:c\":2}}"), EvalContext{Now: testNow}))
}
