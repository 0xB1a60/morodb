package jqf

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func mustParse(t *testing.T, expr string) Filter {
	t.Helper()
	f, err := Parse(expr)
	require.NoError(t, err, "Parse(%q) unexpected error", expr)
	return *f
}

func assertError(t *testing.T, expr string) {
	t.Helper()
	_, err := Parse(expr)
	require.Error(t, err, "Parse(%q): expected error but got none", expr)
}

func assertErrorContains(t *testing.T, expr string, substr string) {
	t.Helper()
	_, err := Parse(expr)
	require.Error(t, err, "Parse(%q): expected error containing %q but got none", expr, substr)
	require.Contains(t, err.Error(), substr, "Parse(%q): error does not contain expected substring", expr)
}

func assertGroup(t *testing.T, g Group, logic string, condCount, groupCount int) {
	t.Helper()
	require.Equal(t, logic, g.Logic, "Logic")
	require.Len(t, g.Conditions, condCount, "Conditions")
	require.Len(t, g.Groups, groupCount, "Groups")
}

func assertCond(t *testing.T, c Condition, op string, value any) {
	t.Helper()
	require.Equal(t, op, c.Operator, "Operator")
	require.Equal(t, value, c.Value, "Value")
}

func assertPath(t *testing.T, c Condition, keys ...string) {
	t.Helper()
	require.Len(t, c.Path, len(keys), "Path length (%v)", c.Path)
	for i, k := range keys {
		require.Equal(t, k, c.Path[i].Key, "Path[%d]", i)
	}
}

// STRUCTURE — single condition
func TestSingleCondition(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "age > 30")
	assertGroup(t, f.Root, "AND", 1, 0)
	assertCond(t, f.Root.Conditions[0], ">", 30.0)
	assertPath(t, f.Root.Conditions[0], "age")
}

func TestSingleConditionIsAndGroup(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name = "Alice"`)
	require.Equal(t, "AND", f.Root.Logic, "single condition: want Logic=AND")
}

func TestSinglePresent(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "x present")
	assertGroup(t, f.Root, "AND", 1, 0)
	assertCond(t, f.Root.Conditions[0], "present", nil)
}

func TestSingleNotPresent(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "x not present")
	assertGroup(t, f.Root, "AND", 1, 0)
	assertCond(t, f.Root.Conditions[0], "not_present", nil)
}

func TestSingleIncludes(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `roles includes "admin"`)
	assertGroup(t, f.Root, "AND", 1, 0)
	assertCond(t, f.Root.Conditions[0], "includes", "admin")
}

func TestSingleNotIncludes(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `roles not includes "banned"`)
	assertGroup(t, f.Root, "AND", 1, 0)
	assertCond(t, f.Root.Conditions[0], "not_includes", "banned")
}

// STRUCTURE — AND
func TestPureAndTwo(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `age > 18 AND city = "Paris"`)
	assertGroup(t, f.Root, "AND", 2, 0)
	assertCond(t, f.Root.Conditions[0], ">", 18.0)
	assertCond(t, f.Root.Conditions[1], "=", "Paris")
}

func TestPureAndThree(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `age > 18 AND city = "Paris" AND active = true`)
	assertGroup(t, f.Root, "AND", 3, 0)
}

func TestPureAndFour(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `a = 1 AND b = 2 AND c = 3 AND d = 4`)
	assertGroup(t, f.Root, "AND", 4, 0)
}

func TestAndMixedOperators(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `age >= 18 AND age <= 65`)
	assertGroup(t, f.Root, "AND", 2, 0)
	assertCond(t, f.Root.Conditions[0], ">=", 18.0)
	assertCond(t, f.Root.Conditions[1], "<=", 65.0)
}

func TestAndWithPresent(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `profile.avatar present AND age > 18`)
	assertGroup(t, f.Root, "AND", 2, 0)
	assertCond(t, f.Root.Conditions[0], "present", nil)
}

func TestAndWithNotPresent(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `deleted_at not present AND active = true`)
	assertGroup(t, f.Root, "AND", 2, 0)
}

func TestAndWithIncludes(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `roles includes "admin" AND active = true`)
	assertGroup(t, f.Root, "AND", 2, 0)
}

func TestAndWithNotIncludes(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `roles not includes "banned" AND age > 18`)
	assertGroup(t, f.Root, "AND", 2, 0)
}

// STRUCTURE — OR
func TestPureOrTwo(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `city = "Paris" OR city = "London"`)
	assertGroup(t, f.Root, "OR", 2, 0)
	assertCond(t, f.Root.Conditions[0], "=", "Paris")
	assertCond(t, f.Root.Conditions[1], "=", "London")
}

func TestPureOrThree(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `city = "Paris" OR city = "London" OR city = "Berlin"`)
	assertGroup(t, f.Root, "OR", 3, 0)
}

func TestPureOrFour(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `status = "a" OR status = "b" OR status = "c" OR status = "d"`)
	assertGroup(t, f.Root, "OR", 4, 0)
}

func TestOrWithPresent(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "avatar present OR thumbnail present")
	assertGroup(t, f.Root, "OR", 2, 0)
}

func TestOrWithNotPresent(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "avatar not present OR thumbnail not present")
	assertGroup(t, f.Root, "OR", 2, 0)
}

// STRUCTURE — mixing AND and OR without parentheses is a parse error
func TestMixedAndOrNoParensBasic(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `age > 30 AND city = "Paris" OR status = "active"`, "cannot mix AND and OR")
}

func TestMixedAndOrNoParensRight(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `a = 1 OR b = 2 AND c = 3`, "cannot mix AND and OR")
}

func TestMixedAndOrNoParensBothSides(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `a = 1 AND b = 2 OR c = 3 AND d = 4`, "cannot mix AND and OR")
}

func TestMixedAndOrWithParens(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `(a = 1 OR b = 2) AND (c = 3 OR d = 4)`)
	assertGroup(t, f.Root, "AND", 0, 2)
	assertGroup(t, f.Root.Groups[0], "OR", 2, 0)
	assertGroup(t, f.Root.Groups[1], "OR", 2, 0)
}

func TestMixedOrAndWithParens(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `(age > 30 AND city = "Paris") OR status = "active"`)
	assertGroup(t, f.Root, "OR", 1, 1)
	assertCond(t, f.Root.Conditions[0], "=", "active")
	assertGroup(t, f.Root.Groups[0], "AND", 2, 0)
}

// STRUCTURE — parentheses
func TestParensOrInsideAnd(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `(status = "active" OR status = "pending") AND address."zip.code" = "75001"`)
	assertGroup(t, f.Root, "AND", 1, 1)
	assertCond(t, f.Root.Conditions[0], "=", "75001")
	assertGroup(t, f.Root.Groups[0], "OR", 2, 0)
	assertCond(t, f.Root.Groups[0].Conditions[0], "=", "active")
	assertCond(t, f.Root.Groups[0].Conditions[1], "=", "pending")
}

func TestParensInMiddleOfAnd(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `age > 18 AND (status = "active" OR status = "pending") AND zip = "75001"`)
	assertGroup(t, f.Root, "AND", 2, 1)
}

func TestTwoParenGroups(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `(a = 1 OR b = 2) AND (c = 3 OR d = 4)`)
	assertGroup(t, f.Root, "AND", 0, 2)
	assertGroup(t, f.Root.Groups[0], "OR", 2, 0)
	assertGroup(t, f.Root.Groups[1], "OR", 2, 0)
}

func TestParensRedundant(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `(age > 30)`)
	assertGroup(t, f.Root, "AND", 1, 0)
}

func TestParensNested(t *testing.T) {
	t.Parallel()

	mustParse(t, `((age > 30 AND city = "Paris"))`)
}

func TestMultipleOrBranches(t *testing.T) {
	t.Parallel()

	mustParse(t, `(age > 18 AND city = "Paris") OR (age > 21 AND city = "London") OR (age > 25 AND city = "Berlin")`)
}

// PATH — basic
func TestPathSingleSegment(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name = "Alice"`)
	assertPath(t, f.Root.Conditions[0], "name")
}

func TestPathTwoSegments(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `address.city = "Paris"`)
	assertPath(t, f.Root.Conditions[0], "address", "city")
}

func TestPathThreeSegments(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `a.b.c = "x"`)
	assertPath(t, f.Root.Conditions[0], "a", "b", "c")
}

func TestPathFourSegments(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `a.b.c.d = "x"`)
	assertPath(t, f.Root.Conditions[0], "a", "b", "c", "d")
}

func TestPathUnderscore(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `first_name = "Alice"`)
	assertPath(t, f.Root.Conditions[0], "first_name")
}

func TestPathLeadingUnderscore(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `_private = "x"`)
	assertPath(t, f.Root.Conditions[0], "_private")
}

func TestPathMixedCase(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `firstName = "Alice"`)
	assertPath(t, f.Root.Conditions[0], "firstName")
}

// PATH — quoted segments
func TestPathQuotedWithDot(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `address."zip.code" = "75001"`)
	c := f.Root.Conditions[0]
	require.Equal(t, "zip.code", c.Path[1].Key)
}

func TestPathFullyQuoted(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `"weird.key"."nested.key" = "value"`)
	c := f.Root.Conditions[0]
	require.Equal(t, "weird.key", c.Path[0].Key, "unexpected path: %v", c.Path)
	require.Equal(t, "nested.key", c.Path[1].Key, "unexpected path: %v", c.Path)
}

func TestPathQuotedWithSpaces(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `"field with spaces" = "x"`)
	require.Equal(t, "field with spaces", f.Root.Conditions[0].Path[0].Key)
}

func TestPathQuotedWithEscapedQuote(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `"key\"quoted\"" = "value"`)
	require.Equal(t, `key"quoted"`, f.Root.Conditions[0].Path[0].Key)
}

func TestPathQuotedWithSpecialChars(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `"@type" = "Person"`)
	require.Equal(t, "@type", f.Root.Conditions[0].Path[0].Key)
}

func TestPathMixedQuotedUnquoted(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `normal."dotted.key".again = "x"`)
	c := f.Root.Conditions[0]
	require.Len(t, c.Path, 3)
	require.Equal(t, "normal", c.Path[0].Key, "unexpected path: %v", c.Path)
	require.Equal(t, "dotted.key", c.Path[1].Key, "unexpected path: %v", c.Path)
	require.Equal(t, "again", c.Path[2].Key, "unexpected path: %v", c.Path)
}

// PATH — array index
func TestArrayIndexZero(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "orders[0].price > 100")
	c := f.Root.Conditions[0]
	require.NotNil(t, c.Path[1].Index)
	require.Equal(t, 0, *c.Path[1].Index)
}

func TestArrayIndexFive(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "orders[5] present")
	c := f.Root.Conditions[0]
	require.NotNil(t, c.Path[1].Index)
	require.Equal(t, 5, *c.Path[1].Index)
}

func TestArrayIndexLarge(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `items[99].name = "x"`)
	c := f.Root.Conditions[0]
	require.NotNil(t, c.Path[1].Index)
	require.Equal(t, 99, *c.Path[1].Index)
}

func TestArrayIndexNestedPath(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "orders[0].item.price > 10")
	c := f.Root.Conditions[0]
	require.Len(t, c.Path, 4)
	require.Equal(t, "orders", c.Path[0].Key, "unexpected path: %v", c.Path)
	require.Equal(t, "item", c.Path[2].Key, "unexpected path: %v", c.Path)
	require.Equal(t, "price", c.Path[3].Key, "unexpected path: %v", c.Path)
	require.NotNil(t, c.Path[1].Index, "want index 0")
	require.Equal(t, 0, *c.Path[1].Index, "want index 0")
}

func TestArrayIndexNotPresent(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "orders[5] not present")
	c := f.Root.Conditions[0]
	require.NotNil(t, c.Path[1].Index, "want index 5")
	require.Equal(t, 5, *c.Path[1].Index, "want index 5")
	require.Equal(t, "not_present", c.Operator)
}

func TestMultipleIndexesInPath(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "matrix[0][1] = 5")
	c := f.Root.Conditions[0]
	require.Len(t, c.Path, 3)
	require.NotNil(t, c.Path[1].Index, "want index 0 at position 1")
	require.Equal(t, 0, *c.Path[1].Index, "want index 0 at position 1")
	require.NotNil(t, c.Path[2].Index, "want index 1 at position 2")
	require.Equal(t, 1, *c.Path[2].Index, "want index 1 at position 2")
}

// PATH — fan-out
func TestFanOutBasic(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "orders[].price > 50")
	require.True(t, f.Root.Conditions[0].Path[1].FanOut, "expected fan-out at path[1]")
}

func TestFanOutNested(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `orders[].item.tags includes "sale"`)
	c := f.Root.Conditions[0]
	require.True(t, c.Path[1].FanOut, "expected fan-out at path[1]")
	require.Equal(t, "item", c.Path[2].Key, "unexpected path: %v", c.Path)
	require.Equal(t, "tags", c.Path[3].Key, "unexpected path: %v", c.Path)
}

func TestFanOutPresent(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "items[] present", "fan-out")
}

func TestFanOutWithIncludes(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `items[].tags includes "featured"`)
	c := f.Root.Conditions[0]
	require.True(t, c.Path[1].FanOut, "expected fan-out")
	require.Equal(t, "includes", c.Operator)
}

// VALUES
func TestValueString(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name = "Alice"`)
	assertCond(t, f.Root.Conditions[0], "=", "Alice")
}

func TestValueEmptyString(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name = ""`)
	assertCond(t, f.Root.Conditions[0], "=", "")
}

func TestValueStringWithSpaces(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name = "Alice Smith"`)
	assertCond(t, f.Root.Conditions[0], "=", "Alice Smith")
}

func TestValueStringEscapedQuote(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name = "Alice \"The Great\" Smith"`)
	assertCond(t, f.Root.Conditions[0], "=", `Alice "The Great" Smith`)
}

func TestValueInteger(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "age = 42")
	assertCond(t, f.Root.Conditions[0], "=", 42.0)
}

func TestValueZero(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "count = 0")
	assertCond(t, f.Root.Conditions[0], "=", 0.0)
}

func TestValueFloat(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "price = 9.99")
	assertCond(t, f.Root.Conditions[0], "=", 9.99)
}

func TestValueNegativeInteger(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "temp = -10")
	assertCond(t, f.Root.Conditions[0], "=", -10.0)
}

func TestValueNegativeFloat(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "balance = -0.5")
	assertCond(t, f.Root.Conditions[0], "=", -0.5)
}

func TestValueNegativeGt(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "temp > -10")
	assertCond(t, f.Root.Conditions[0], ">", -10.0)
}

func TestValueNegativeLt(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "temp < -10")
	assertCond(t, f.Root.Conditions[0], "<", -10.0)
}

func TestValueNegativeGte(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "temp >= -10")
	assertCond(t, f.Root.Conditions[0], ">=", -10.0)
}

func TestValueNegativeLte(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "temp <= -10")
	assertCond(t, f.Root.Conditions[0], "<=", -10.0)
}

func TestValueNegativeNeq(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "temp != -10")
	assertCond(t, f.Root.Conditions[0], "!=", -10.0)
}

func TestValueNegativeFloatComparison(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "balance >= -0.5")
	assertCond(t, f.Root.Conditions[0], ">=", -0.5)
}

func TestValueBoolTrue(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "active = true")
	assertCond(t, f.Root.Conditions[0], "=", true)
}

func TestValueBoolFalse(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "deleted = false")
	assertCond(t, f.Root.Conditions[0], "=", false)
}

func TestValueBoolNeq(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "active != false")
	assertCond(t, f.Root.Conditions[0], "!=", false)
}

func TestAllComparators(t *testing.T) {
	t.Parallel()

	cases := []struct {
		op  string
		val float64
	}{
		{"=", 30}, {"!=", 30}, {">", 30}, {"<", 30}, {">=", 30}, {"<=", 30},
	}
	for _, tc := range cases {
		f := mustParse(t, "age "+tc.op+" 30")
		assertCond(t, f.Root.Conditions[0], tc.op, tc.val)
	}
}

// WHITESPACE
func TestExtraWhitespace(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "  age   >   30  ")
	assertCond(t, f.Root.Conditions[0], ">", 30.0)
}

func TestTabsAsWhitespace(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "age\t>\t30")
	assertCond(t, f.Root.Conditions[0], ">", 30.0)
}

func TestWhitespaceBetweenAndOr(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `age > 18   AND   city = "Paris"`)
	assertGroup(t, f.Root, "AND", 2, 0)
}

// COMPLEX VALID EXPRESSIONS
func TestComplexThreeAnd(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `age > 18 AND address.city = "Paris" AND roles includes "member"`)
	assertGroup(t, f.Root, "AND", 3, 0)
}

func TestComplexArrayIndexTwo(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `orders[0].price > 100 AND orders[0].status = "active"`)
	assertGroup(t, f.Root, "AND", 2, 0)
}

func TestComplexPresentAndAge(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "profile.avatar present AND age > 18")
	assertGroup(t, f.Root, "AND", 2, 0)
}

func TestComplexFanOutAndIncludes(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `orders[].price > 50 AND tags includes "sale"`)
	assertGroup(t, f.Root, "AND", 2, 0)
}

func TestComplexNestedParenWithAnd(t *testing.T) {
	t.Parallel()

	mustParse(t, `age > 18 AND (status = "active" OR status = "pending") AND address."zip.code" = "75001"`)
}

func TestComplexMultipleBranches(t *testing.T) {
	t.Parallel()

	mustParse(t, `(age > 18 AND city = "Paris") OR (age > 21 AND city = "London") OR (age > 25 AND city = "Berlin")`)
}

func TestComplexDeepPath(t *testing.T) {
	t.Parallel()

	mustParse(t, `user.profile.address.city = "Paris" AND user.profile.age > 18`)
}

func TestComplexQuotedPathWithOr(t *testing.T) {
	t.Parallel()

	mustParse(t, `address."zip.code" = "75001" OR address."zip.code" = "75002"`)
}

func TestComplexFanOutWithPresent(t *testing.T) {
	t.Parallel()

	mustParse(t, `orders[].item present AND active = true`)
}

func TestComplexIncludesNotIncludesCombo(t *testing.T) {
	t.Parallel()

	mustParse(t, `roles includes "admin" AND roles not includes "banned" AND age > 18`)
}

func TestComplexAllOperators(t *testing.T) {
	t.Parallel()

	mustParse(t, `age >= 18 AND age <= 65 AND name != "Bot" AND active = true AND profile.avatar present AND roles includes "member" AND roles not includes "banned"`)
}

// DUPLICATE DETECTION
func TestDuplicateSimpleInAnd(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age > 30 AND age > 30", "duplicate")
}

func TestDuplicateSimpleInOr(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age > 30 OR age > 30", "duplicate")
}

func TestDuplicateAcrossOrBranches(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `(age > 30 AND city = "Paris") OR (age > 30 AND city = "London")`, "duplicate")
}

func TestDuplicatePresent(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "profile.avatar present AND profile.avatar present", "duplicate")
}

func TestDuplicateNotPresent(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "profile.avatar not present AND profile.avatar not present", "duplicate")
}

func TestDuplicateIncludes(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `roles includes "admin" AND roles includes "admin"`, "duplicate")
}

func TestDuplicateNotIncludes(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `roles not includes "banned" AND roles not includes "banned"`, "duplicate")
}

func TestDuplicateStringEq(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `status = "active" AND status = "active"`, "duplicate")
}

func TestDuplicateBoolTrue(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "active = true AND active = true", "duplicate")
}

func TestDuplicateBoolFalse(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "active = false AND active = false", "duplicate")
}

func TestDuplicateNumeric(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age > 30 AND age > 30", "duplicate")
}

func TestDuplicateNestedPath(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `address.city = "Paris" AND address.city = "Paris"`, "duplicate")
}

func TestDuplicateThreeConditions(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `age > 18 AND city = "Paris" AND age > 18`, "duplicate")
}

// CONTRADICTION — present / not present
func TestContradictionPresentNotPresent(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "x present AND x not present", "contradiction")
}

func TestContradictionPresentNotPresentNested(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `age > 18 AND profile.avatar present AND profile.avatar not present`, "contradiction")
}

func TestContradictionPresentNotPresentDeepPath(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `a.b.c present AND a.b.c not present`, "contradiction")
}

func TestAlwaysTrueOrPresentNotPresent(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "x present OR x not present", "always true: this filter matches every document")
}

func TestValidOrPresentNotPresentWithAnd(t *testing.T) {
	t.Parallel()

	mustParse(t, `(x present AND age > 21) OR (x not present AND name = "a")`)
	// over 21 already meets the first branch whenever x is present, so "x not present" adds nothing
	assertErrorContains(t, `(x present AND age > 18) OR (x not present AND age > 21)`, "redundant")
}

// CONTRADICTION — bool
func TestContradictionBoolTrueFalse(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "active = true AND active = false", "contradiction")
}

func TestContradictionBoolFalseTrue(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "active = false AND active = true", "contradiction")
}

func TestContradictionBoolNestedInAnd(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `age > 18 AND active = true AND active = false`, "contradiction")
}

func TestValidOrBoolTrueFalse(t *testing.T) {
	t.Parallel()

	mustParse(t, "active = true OR active = false")
}

func TestRedundantBoolNeq(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "active = true AND active != false", "redundant")
}

// CONTRADICTION — string
func TestContradictionStringTwoEquals(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `status = "active" AND status = "pending"`, "contradiction")
}

func TestContradictionStringEqNeqSameValue(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `status = "active" AND status != "active"`, "contradiction")
}

func TestContradictionStringNestedInAnd(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `age > 18 AND status = "active" AND status = "pending"`, "contradiction")
}

func TestContradictionStringDeepPath(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `a.b.c = "x" AND a.b.c = "y"`, "contradiction")
}

// The includes / not includes contradiction message shows the internal key of the value
// (`f:1`, `s:"a"`, `dd:1735689600000000000`) instead of the value written in the filter.
func TestContradictionIncludesNotIncludesShowsTheValue(t *testing.T) {
	t.Parallel()

	_, err := Parse(`x includes 1 AND x not includes 1`)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "f:1")

	_, err = Parse(`x includes 2025-01-01 AND x not includes 2025-01-01`)
	require.Error(t, err)
	require.Contains(t, err.Error(), "2025-01-01")
}

func TestValidOrStringDifferentEquals(t *testing.T) {
	t.Parallel()

	mustParse(t, `status = "active" OR status = "pending"`)
}

func TestRedundantStringNeqDifferentValue(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `status = "active" AND status != "pending"`, "redundant")
}

func TestValidStringMultipleNeq(t *testing.T) {
	t.Parallel()

	mustParse(t, `status != "deleted" AND status != "banned"`)
}

// CONTRADICTION — numeric
func TestContradictionNumericGtLt(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age > 30 AND age < 10", "contradiction")
}

func TestContradictionNumericGteLte(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age >= 50 AND age <= 20", "contradiction")
}

func TestContradictionNumericStrictBoundary(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age > 10 AND age < 10", "contradiction")
}

func TestContradictionNumericEqualBoundaryStrict(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age >= 10 AND age < 10", "contradiction")
}

func TestContradictionNumericTwoEq(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 30 AND age = 40", "contradiction")
}

// `x = v AND x != v` is rejected as a contradiction for strings, but not for numbers, booleans and dates,
// where no document can satisfy it either.
func TestContradictionEqNeqSameValueNonString(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `age = 30 AND age != 30`, "contradiction")
	assertErrorContains(t, `active = true AND active != true`, "contradiction")
	assertErrorContains(t, `d = 2025-01-01 AND d != 2025-01-01`, "contradiction")
	assertErrorContains(t, `d = 2025-01-01T12:00:00Z AND d != 2025-01-01T12:00:00Z`, "contradiction")
}

// A field holds a single JSON value, so requiring it to equal values of two different types
// can never be satisfied, yet the contradiction check only compares values of the same type.
func TestContradictionEqDifferentTypes(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x = "a" AND x = 5`, "contradiction")
	assertErrorContains(t, `x = 5 AND x = true`, "contradiction")
	assertErrorContains(t, `x = "a" AND x = true`, "contradiction")
	assertErrorContains(t, `x = 5 AND x = 2025-01-01`, "contradiction")
}

func TestContradictionNumericEqBelowGt(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 5 AND age > 10", "contradiction")
}

func TestContradictionNumericEqAboveLt(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 30 AND age < 20", "contradiction")
}

func TestContradictionNumericEqAboveGt(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 30 AND age > 50", "contradiction")
}

func TestContradictionNumericEqBelowLte(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 5 AND age <= 4", "contradiction")
}

func TestContradictionNumericNestedInAnd(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `city = "Paris" AND age > 50 AND age < 10`, "contradiction")
}

func TestContradictionNumericGtLtNegative(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "temp > -10 AND temp < -30", "contradiction")
}

func TestContradictionNumericGteLteNegative(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "temp >= -20 AND temp <= -50", "contradiction")
}

func TestContradictionNumericStrictBoundaryNegative(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "temp > -10 AND temp < -10", "contradiction")
}

func TestContradictionNumericEqualBoundaryStrictNegative(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "temp >= -10 AND temp < -10", "contradiction")
}

func TestContradictionNumericTwoEqNegative(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "temp = -10 AND temp = -20", "contradiction")
}

func TestContradictionNumericEqBelowGtNegative(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "temp = -20 AND temp > -10", "contradiction")
}

func TestContradictionNumericEqAboveLtNegative(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "temp = -5 AND temp < -10", "contradiction")
}

func TestContradictionNumericRangeStraddlingZero(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "delta > 5 AND delta < -5", "contradiction")
}

func TestValidNumericRangeGtLt(t *testing.T) {
	t.Parallel()

	mustParse(t, "age > 10 AND age < 50")
}

func TestValidNumericRangeGteLte(t *testing.T) {
	t.Parallel()

	mustParse(t, "age >= 18 AND age <= 65")
}

func TestRedundantNumericEqInsideRange(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 30 AND age > 20", "redundant")
	assertErrorContains(t, "age = 30 AND age < 40", "redundant")
	assertErrorContains(t, "age = 30 AND age >= 20 AND age <= 40", "redundant")
}

func TestValidNumericRangeNegative(t *testing.T) {
	t.Parallel()

	mustParse(t, "temp > -50 AND temp < -10")
	mustParse(t, "temp >= -65 AND temp <= -18")
}

func TestRedundantNumericEqInsideNegativeRange(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "temp = -30 AND temp > -40", "redundant")
	assertErrorContains(t, "temp = -30 AND temp < -20", "redundant")
	assertErrorContains(t, "temp = -30 AND temp >= -40 AND temp <= -20", "redundant")
}

func TestValidNumericRangeStraddlingZero(t *testing.T) {
	t.Parallel()

	mustParse(t, "delta >= -10 AND delta <= 10")
	assertErrorContains(t, "delta = 0 AND delta >= -10 AND delta <= 10", "redundant")
}

func TestValidOrNumericContradiction(t *testing.T) {
	t.Parallel()

	mustParse(t, "age > 30 OR age < 10")
}

func TestValidNumericNeq(t *testing.T) {
	t.Parallel()

	mustParse(t, "age > 18 AND age != 21")
}

// CONTRADICTION — includes / not includes
func TestContradictionIncludesNotIncludes(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `roles includes "admin" AND roles not includes "admin"`, "contradiction")
}

func TestContradictionIncludesNotIncludesNestedPath(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `user.roles includes "admin" AND user.roles not includes "admin"`, "contradiction")
}

func TestValidIncludesNotIncludesDifferentValues(t *testing.T) {
	t.Parallel()

	mustParse(t, `roles includes "admin" AND roles not includes "banned"`)
}

func TestValidOrIncludesNotIncludes(t *testing.T) {
	t.Parallel()

	mustParse(t, `roles includes "admin" OR roles not includes "admin"`)
}

func TestValidMultipleIncludes(t *testing.T) {
	t.Parallel()

	mustParse(t, `roles includes "admin" AND tags includes "featured"`)
}

func TestValidMultipleNotIncludes(t *testing.T) {
	t.Parallel()

	mustParse(t, `roles not includes "banned" AND roles not includes "deleted"`)
}

// PARSE ERRORS
func TestErrorEmptyExpression(t *testing.T) {
	t.Parallel()

	assertError(t, ``)
}

func TestErrorOnlyWhitespace(t *testing.T) {
	t.Parallel()

	assertError(t, `   `)
}

func TestErrorUnclosedParen(t *testing.T) {
	t.Parallel()

	assertError(t, `(age > 30`)
}

func TestErrorExtraCloseParen(t *testing.T) {
	t.Parallel()

	assertError(t, `age > 30)`)
}

func TestErrorMissingValueAfterEq(t *testing.T) {
	t.Parallel()

	assertError(t, `age =`)
}

func TestErrorMissingValueAfterGt(t *testing.T) {
	t.Parallel()

	assertError(t, `age >`)
}

func TestErrorMissingValueAfterLt(t *testing.T) {
	t.Parallel()

	assertError(t, `age <`)
}

func TestErrorInvalidComparatorDouble(t *testing.T) {
	t.Parallel()

	assertError(t, `age >> 30`)
}

func TestErrorInvalidComparatorDoubleLt(t *testing.T) {
	t.Parallel()

	assertError(t, `age << 30`)
}

func TestErrorUnquotedStringValue(t *testing.T) {
	t.Parallel()

	assertError(t, `name = Alice`)
}

func TestErrorEmptyPath(t *testing.T) {
	t.Parallel()

	assertError(t, `. present`)
}

func TestErrorUnclosedString(t *testing.T) {
	t.Parallel()

	assertError(t, `name = "Alice`)
}

func TestErrorUnclosedStringInPath(t *testing.T) {
	t.Parallel()

	assertError(t, `"open.path = "value"`)
}

func TestErrorBangWithoutEquals(t *testing.T) {
	t.Parallel()

	assertError(t, `age ! 30`)
}

func TestErrorStandaloneMinus(t *testing.T) {
	t.Parallel()

	assertError(t, `age > -`)
}

func TestErrorNegativeIndex(t *testing.T) {
	t.Parallel()

	assertError(t, `orders[-1].price > 10`)
}

func TestErrorFloatIndex(t *testing.T) {
	t.Parallel()

	assertError(t, `orders[1.5].price > 10`)
}

func TestErrorTrailingToken(t *testing.T) {
	t.Parallel()

	assertError(t, `age > 30 extra`)
}

func TestErrorMissingOperator(t *testing.T) {
	t.Parallel()

	assertError(t, `age 30`)
}

func TestErrorOrWithoutRight(t *testing.T) {
	t.Parallel()

	assertError(t, `age > 30 OR`)
}

func TestErrorAndWithoutRight(t *testing.T) {
	t.Parallel()

	assertError(t, `age > 30 AND`)
}

func TestErrorOrWithoutLeft(t *testing.T) {
	t.Parallel()

	assertError(t, `OR age > 30`)
}

func TestErrorAndWithoutLeft(t *testing.T) {
	t.Parallel()

	assertError(t, `AND age > 30`)
}

func TestErrorMissingCloseBracket(t *testing.T) {
	t.Parallel()

	assertError(t, `orders[0.price > 10`)
}

// PathSegment.String() — all three branches
func TestPathSegmentStringFanOut(t *testing.T) {
	t.Parallel()

	seg := PathSegment{FanOut: true}
	require.Equal(t, "[]", seg.String())
}

func TestPathSegmentStringIndex(t *testing.T) {
	t.Parallel()

	idx := 7
	seg := PathSegment{Index: &idx}
	require.Equal(t, "[7]", seg.String())
}

func TestPathSegmentStringKey(t *testing.T) {
	t.Parallel()

	seg := PathSegment{Key: "foo"}
	require.Equal(t, "foo", seg.String())
}

// Condition.String() — string value, numeric value, nil value
func TestConditionStringStringValue(t *testing.T) {
	t.Parallel()

	c := Condition{
		Path:     []PathSegment{{Key: "name"}},
		Operator: "=",
		Value:    "Alice",
	}
	require.Equal(t, `name = "Alice"`, c.String())
}

func TestConditionStringNumericValue(t *testing.T) {
	t.Parallel()

	c := Condition{
		Path:     []PathSegment{{Key: "age"}},
		Operator: ">",
		Value:    30.0,
	}
	require.Equal(t, "age > 30", c.String())
}

func TestConditionStringNilValue(t *testing.T) {
	t.Parallel()

	c := Condition{
		Path:     []PathSegment{{Key: "x"}},
		Operator: "present",
		Value:    nil,
	}
	require.Equal(t, "x present", c.String())
}

func TestPathSegmentsToStringIndex(t *testing.T) {
	t.Parallel()

	idx := 2
	segs := []PathSegment{{Key: "orders"}, {Index: &idx}, {Key: "price"}}
	require.Equal(t, "orders[2].price", pathSegmentsToString(segs))
}

func TestPathSegmentsToStringFanOut(t *testing.T) {
	t.Parallel()

	segs := []PathSegment{{Key: "orders"}, {FanOut: true}, {Key: "price"}}
	require.Equal(t, "orders[].price", pathSegmentsToString(segs))
}

// Lexer — escape sequences other than \"
func TestLexerBackslashNonQuote(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name = "\n"`)
	require.Equal(t, `\n`, f.Root.Conditions[0].Value)
}

func TestLexerBackslashAtEndOfString(t *testing.T) {
	t.Parallel()

	assertError(t, `name = "foo\`)
}

// Lexer — tokenType.String() fallback
func TestTokenTypeStringUnknown(t *testing.T) {
	t.Parallel()

	unknown := tokenType(9999)
	want := fmt.Sprintf("tokenType(%d)", 9999)
	require.Equal(t, want, unknown.String())
}

// Lexer — all keyword token types produce correct values
func TestTokenTypeStringKnown(t *testing.T) {
	t.Parallel()

	cases := []struct {
		tt   tokenType
		want string
	}{
		{tokenIdent, "IDENT"},
		{tokenString, "STRING"},
		{tokenNumber, "NUMBER"},
		{tokenDot, "."},
		{tokenLBracket, "["},
		{tokenRBracket, "]"},
		{tokenFanOut, "[]"},
		{tokenEq, "="},
		{tokenNeq, "!="},
		{tokenGt, ">"},
		{tokenLt, "<"},
		{tokenGte, ">="},
		{tokenLte, "<="},
		{tokenAnd, "AND"},
		{tokenOr, "OR"},
		{tokenNot, "not"},
		{tokenPresent, "present"},
		{tokenIncludes, "includes"},
		{tokenStarts, "starts"},
		{tokenEnds, "ends"},
		{tokenContains, "contains"},
		{tokenTrue, "true"},
		{tokenFalse, "false"},
		{tokenLParen, "("},
		{tokenRParen, ")"},
		{tokenEOF, "EOF"},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, tc.tt.String())
	}
}

// Lexer — unexpected character
func TestLexerUnexpectedChar(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age @ 30", "unexpected character")
}

func TestLexerUnexpectedCharHash(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age # 30", "unexpected character")
}

// Parser — expect() error path (wrong token)
func TestParserMissingRBracket(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "orders[0 present", "expected ]")
}

// Parser — parseSegment failure (non-ident, non-string first token)
func TestParserSegmentStartsWithNumber(t *testing.T) {
	t.Parallel()

	assertError(t, "42 > 10")
}

// Parser — fan-out immediately after another fan-out (multi fan-out)
func TestFanOutMultipleSegments(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `orders[].items[].name = "x"`)
	c := f.Root.Conditions[0]
	require.Len(t, c.Path, 5)
	require.True(t, c.Path[1].FanOut, "expected fan-out at path[1]")
	require.True(t, c.Path[3].FanOut, "expected fan-out at path[3]")
}

func TestFanOutAtEndNotPresent(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "orders[] not present", "fan-out")
}

func TestFanOutAtEndEq(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `orders[] = "x"`, "fan-out")
}

func TestFanOutAtEndIncludes(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `orders[] includes "x"`, "fan-out")
}

// Parser — array index with non-integer number
func TestArrayIndexFloat(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "orders[1.5].price > 0", "non-negative integer")
}

func TestArrayIndexNegative(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "orders[-1].price > 0", "non-negative integer")
}

// Parser — missing integer inside brackets (not a number token)
func TestArrayIndexMissingNumber(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `orders["key"].price > 0`, "expected integer index")
}

// Values — includes/not includes with number and bool
func TestIncludesNumericValue(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "scores includes 42")
	assertCond(t, f.Root.Conditions[0], "includes", 42.0)
}

func TestNotIncludesNumericValue(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "scores not includes 0")
	assertCond(t, f.Root.Conditions[0], "not_includes", 0.0)
}

func TestIncludesBoolTrue(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "flags includes true")
	assertCond(t, f.Root.Conditions[0], "includes", true)
}

func TestNotIncludesBoolFalse(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "flags not includes false")
	assertCond(t, f.Root.Conditions[0], "not_includes", false)
}

// Validation — contradiction: includes/not includes with numeric and bool value
func TestContradictionIncludesNotIncludesNumeric(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "scores includes 5 AND scores not includes 5", "contradiction")
}

func TestContradictionIncludesNotIncludesBool(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "flags includes true AND flags not includes true", "contradiction")
}

// Validation — contradiction: numeric range boundary cases
func TestValidNumericBothClosedSamePoint(t *testing.T) {
	t.Parallel()

	mustParse(t, "age >= 10 AND age <= 10")
}

func TestContradictionNumericOpenLo(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age > 10 AND age <= 10", "contradiction")
}

func TestRedundantNumericGtAndGte(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age >= 10 AND age > 10", "redundant")
}

func TestRedundantNumericLtAndLte(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age < 10 AND age <= 10", "redundant")
}

func TestContradictionNumericEqAtOpenLo(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 10 AND age > 10", "contradiction")
}

func TestContradictionNumericEqAtOpenHi(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 10 AND age < 10", "contradiction")
}

func TestRedundantNumericEqAtClosedLo(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 10 AND age >= 10", "redundant")
}

func TestRedundantNumericEqAtClosedHi(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 10 AND age <= 10", "redundant")
}

// Validation — deep AND nesting: contradiction inside nested AND
func TestContradictionDeepNestedAnd(t *testing.T) {
	t.Parallel()

	assertErrorContains(t,
		`(active = true AND (x present AND x not present)) AND age > 18`,
		"contradiction")
}

// Validation — checkContradictionsInTree: OR sub-groups are independent
func TestValidOrBranchesIndependentNumeric(t *testing.T) {
	t.Parallel()

	mustParse(t, "(age > 30 AND age < 50) OR (age > 10 AND age < 20)")
}

func TestValidOrBranchesIndependentString(t *testing.T) {
	t.Parallel()

	mustParse(t, `(status = "active" AND role = "admin") OR (status = "pending" AND role = "user")`)
}

// Validation — duplicate across three OR branches
func TestDuplicateAcrossThreeOrBranches(t *testing.T) {
	t.Parallel()

	assertErrorContains(t,
		`(age > 30 AND city = "Paris") OR (age > 30 AND city = "Rome") OR (age > 30 AND city = "Berlin")`,
		"duplicate")
}

// Validation — duplicate present/not present conditions
func TestDuplicatePresentInOr(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "x present OR x present", "duplicate")
}

func TestDuplicateNotPresentInOr(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "x not present OR x not present", "duplicate")
}

// Whitespace — newline inside expression
func TestNewlineWhitespace(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "age > 18\nAND\ncity = \"Paris\"")
	assertGroup(t, f.Root, "AND", 2, 0)
}

// Token string values for non-keyword identifiers (case sensitivity)
func TestCaseSensitiveAndKeyword(t *testing.T) {
	t.Parallel()

	assertError(t, `age > 18 and city = "Paris"`)
}

func TestCaseSensitiveOrKeyword(t *testing.T) {
	t.Parallel()

	assertError(t, `age > 18 or city = "Paris"`)
}

func TestCaseSensitivePresentKeyword(t *testing.T) {
	t.Parallel()

	assertError(t, "x Present")
}

func TestCaseSensitiveTrueKeyword(t *testing.T) {
	t.Parallel()

	assertError(t, "active = True")
}

// Path — first segment cannot be fan-out or index
func TestPathCannotStartWithFanOut(t *testing.T) {
	t.Parallel()

	assertError(t, `[] = "x"`)
}

func TestPathCannotStartWithIndex(t *testing.T) {
	t.Parallel()

	assertError(t, `[0] = "x"`)
}

// Parse — empty parentheses
func TestErrorEmptyParens(t *testing.T) {
	t.Parallel()

	assertError(t, "()")
}

// Parse — deeply nested parentheses
func TestDeeplyNestedParens(t *testing.T) {
	t.Parallel()

	mustParse(t, `(((age > 18)))`)
}

// Parse — single condition in parens followed by AND
func TestParenSingleCondAndAnd(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `(age > 18) AND active = true`)
	assertGroup(t, f.Root, "AND", 2, 0)
}

// pathKey — fan-out and index in path key (coverage for validate.go)
func TestPathKeyFanOut(t *testing.T) {
	t.Parallel()

	idx := 3
	segs := []PathSegment{{Key: "a"}, {FanOut: true}, {Key: "b"}, {Index: &idx}}
	require.Equal(t, "\x00k1:a\x00[]\x00k1:b\x00[3]", pathKey(segs))
}

// condKey — stable key format
func TestCondKeyFormat(t *testing.T) {
	t.Parallel()

	c := Condition{
		Path:     []PathSegment{{Key: "age"}},
		Operator: ">",
		Value:    30.0,
	}
	require.Equal(t, "\x00k3:age|>|f:30", condKey(c))
}

// Contradiction: only one condition on a path — no contradiction possible
func TestSingleNumericCondNoContradiction(t *testing.T) {
	t.Parallel()

	mustParse(t, "age > 18")
}

// Numeric: != does not interact with range bounds
func TestNumericNeqWithRange(t *testing.T) {
	t.Parallel()

	mustParse(t, "age > 10 AND age < 50 AND age != 30")
}

// String: multiple != values do not contradict each other
func TestStringMultipleNeqNoContradiction(t *testing.T) {
	t.Parallel()

	mustParse(t, `status != "a" AND status != "b" AND status != "c"`)
}

// Includes/not includes: different types on same path don't collide
func TestIncludesNotIncludesDifferentTypes(t *testing.T) {
	t.Parallel()

	mustParse(t, `tags includes "5" AND tags not includes "other"`)
}

// Full kitchen-sink valid expression
func TestKitchenSinkValid(t *testing.T) {
	t.Parallel()

	mustParse(t, `age >= 18 AND age <= 65 AND name != "Bot" AND active = true AND profile.avatar present AND roles includes "member" AND roles not includes "banned"`)
}

// parser.peek() — past-end branch (returns tokenEOF sentinel)
func TestParserPeekPastEnd(t *testing.T) {
	t.Parallel()

	p := newParser([]token{{typ: tokenEOF, pos: 0}})
	p.advance()
	tok := p.peek()
	require.Equal(t, tokenEOF, tok.typ, "peek past end")
}

// parseCondition — includes/not includes missing value
func TestErrorIncludesMissingValue(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "roles includes", "expected value")
}

func TestErrorNotIncludesMissingValue(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "roles not includes", "expected value")
}

// "not" modifier — operator coverage
func TestNotStarts(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name not starts "Al"`)
	assertCond(t, f.Root.Conditions[0], "not_starts", "Al")
}

func TestNotEnds(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name not ends "ice"`)
	assertCond(t, f.Root.Conditions[0], "not_ends", "ice")
}

func TestNotContains(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `description not contains "spam"`)
	assertCond(t, f.Root.Conditions[0], "not_contains", "spam")
}

func TestNotPresent(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `profile.avatar not present`)
	assertCond(t, f.Root.Conditions[0], "not_present", nil)
}

func TestNotIncludes(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `roles not includes "banned"`)
	assertCond(t, f.Root.Conditions[0], "not_includes", "banned")
}

func TestNotFollowedByInvalidOperator(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `age not > 30`, `"not" may only precede`)
}

func TestNotFollowedByEquals(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name not = "Alice"`, `"not" may only precede`)
}

func TestNotFollowedByNothing(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name not`, `"not" may only precede`)
}

func TestDuplicateNotStarts(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name not starts "Al" AND name not starts "Al"`, "duplicate")
}

func TestContradictionStartsNotStarts(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name starts "Al" AND name not starts "Al"`, "contradiction")
}

func TestContradictionEndsNotEnds(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name ends "ice" AND name not ends "ice"`, "contradiction")
}

func TestContradictionContainsNotContains(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `description contains "foo" AND description not contains "foo"`, "contradiction")
}

func TestValidStartsAndNotStartsDifferentValues(t *testing.T) {
	t.Parallel()

	mustParse(t, `name starts "Al" AND name not starts "Alb"`)
	// a string starting "Al" never starts "Bo"
	assertErrorContains(t, `name starts "Al" AND name not starts "Bo"`, "redundant")
}

func TestConditionStringNotPresent(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `x not present`)
	require.Equal(t, "x not present", f.Root.Conditions[0].String())
}

func TestConditionStringNotIncludes(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `roles not includes "banned"`)
	require.Equal(t, `roles not includes "banned"`, f.Root.Conditions[0].String())
}

func TestConditionStringNotStarts(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name not starts "Al"`)
	require.Equal(t, `name not starts "Al"`, f.Root.Conditions[0].String())
}

// parseValue — invalid number token (via direct parser construction)
func TestParseValueInvalidNumber(t *testing.T) {
	t.Parallel()

	tokens := []token{
		{typ: tokenIdent, val: "age", pos: 0},
		{typ: tokenGt, val: ">", pos: 4},
		{typ: tokenNumber, val: "1.2.3", pos: 6},
		{typ: tokenEOF, pos: 9},
	}
	p := newParser(tokens)
	_, err := p.parse()
	require.Error(t, err, "expected error for invalid number token")
}

// checkContradictionsInTree — contradiction inside one OR branch
func TestContradictionInsideOrBranchAndGroup(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "(x present AND x not present) OR age > 18", "contradiction")
}

// collectAndConditions — recurse into nested AND sub-group
func TestContradictionNestedAndSubGroup(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "x present AND (x not present AND age > 18)", "contradiction")
}

func TestValidNestedAndSubGroupNoContradiction(t *testing.T) {
	t.Parallel()

	mustParse(t, "x present AND (age > 18 AND active = true)")
}

// checkIncludesNotIncludes — nil value (present/not_present) hits continue branch
func TestIncludesWithPresentOnSamePath(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `roles present AND roles includes "admin"`, "redundant")
}

// STRUCTURE — starts / ends / contains
func TestSingleStarts(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name starts "Al"`)
	assertGroup(t, f.Root, "AND", 1, 0)
	assertCond(t, f.Root.Conditions[0], "starts", "Al")
	assertPath(t, f.Root.Conditions[0], "name")
}

func TestSingleEnds(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name ends "ice"`)
	assertGroup(t, f.Root, "AND", 1, 0)
	assertCond(t, f.Root.Conditions[0], "ends", "ice")
	assertPath(t, f.Root.Conditions[0], "name")
}

func TestSingleContains(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `description contains "foo"`)
	assertGroup(t, f.Root, "AND", 1, 0)
	assertCond(t, f.Root.Conditions[0], "contains", "foo")
	assertPath(t, f.Root.Conditions[0], "description")
}

func TestStartsNestedPath(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `user.email starts "admin"`)
	assertGroup(t, f.Root, "AND", 1, 0)
	assertCond(t, f.Root.Conditions[0], "starts", "admin")
	assertPath(t, f.Root.Conditions[0], "user", "email")
}

func TestEndsNestedPath(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `user.email ends "@example.com"`)
	assertGroup(t, f.Root, "AND", 1, 0)
	assertCond(t, f.Root.Conditions[0], "ends", "@example.com")
}

func TestContainsNestedPath(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `profile.bio contains "engineer"`)
	assertGroup(t, f.Root, "AND", 1, 0)
	assertCond(t, f.Root.Conditions[0], "contains", "engineer")
}

func TestStartsAndEndsCombined(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `email starts "alice" AND email ends "@example.com"`)
	assertGroup(t, f.Root, "AND", 2, 0)
	assertCond(t, f.Root.Conditions[0], "starts", "alice")
	assertCond(t, f.Root.Conditions[1], "ends", "@example.com")
}

func TestAllThreeCombined(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name starts "A" AND name contains "li" AND name ends "e"`)
	assertGroup(t, f.Root, "AND", 3, 0)
}

func TestStartsOrEnds(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name starts "Al" OR name ends "ice"`)
	assertGroup(t, f.Root, "OR", 2, 0)
}

func TestStartsWithAndWithOtherOps(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `name starts "Al" AND age > 18 AND active = true`)
	assertGroup(t, f.Root, "AND", 3, 0)
}

func TestContainsEmptyString(t *testing.T) {
	t.Parallel()

	mustParse(t, `name contains ""`)
}

func TestStartsEmptyString(t *testing.T) {
	t.Parallel()

	mustParse(t, `name starts ""`)
}

func TestEndsEmptyString(t *testing.T) {
	t.Parallel()

	mustParse(t, `name ends ""`)
}

// Parse errors — starts/ends/contains require a string value
func TestErrorStartsNumber(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "name starts 42", "starts/ends/contains require a quoted string")
}

func TestErrorEndsNumber(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "name ends 42", "starts/ends/contains require a quoted string")
}

func TestErrorContainsNumber(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "name contains 42", "starts/ends/contains require a quoted string")
}

func TestErrorStartsBool(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "name starts true", "starts/ends/contains require a quoted string")
}

func TestErrorStartsMissingValue(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "name starts", "starts/ends/contains require a quoted string")
}

func TestErrorEndsMissingValue(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "name ends", "starts/ends/contains require a quoted string")
}

func TestErrorContainsMissingValue(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "name contains", "starts/ends/contains require a quoted string")
}

// Validation — duplicate starts/ends/contains
func TestDuplicateStartsInAnd(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name starts "Al" AND name starts "Al"`, "duplicate")
}

func TestDuplicateEndsInAnd(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name ends "ice" AND name ends "ice"`, "duplicate")
}

func TestDuplicateContainsInAnd(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name contains "li" AND name contains "li"`, "duplicate")
}

func TestDuplicateStartsInOr(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name starts "Al" OR name starts "Al"`, "duplicate")
}

// Validation — contradiction: two incompatible starts values
func TestContradictionTwoStartsIncompatible(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name starts "foo" AND name starts "bar"`, "contradiction")
}

func TestRedundantTwoStartsCompatible(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name starts "foo" AND name starts "foobar"`, "redundant")
}

func TestRedundantTwoStartsSameValue(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name starts "fo" AND name starts "foo"`, "redundant")
}

// Validation — contradiction: two incompatible ends values
func TestContradictionTwoEndsIncompatible(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name ends "foo" AND name ends "bar"`, "contradiction")
}

func TestRedundantTwoEndsCompatible(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name ends "bar" AND name ends "foobar"`, "redundant")
}

// Validation — a starts/ends/contains an = value matches adds nothing
func TestContradictionEqViolatesStarts(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name = "Alice" AND name starts "Bob"`, "contradiction")
}

func TestRedundantEqWithStarts(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name = "Alice" AND name starts "Al"`, "redundant")
}

func TestContradictionEqViolatesEnds(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name = "Alice" AND name ends "Bob"`, "contradiction")
}

func TestRedundantEqWithEnds(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name = "Alice" AND name ends "ice"`, "redundant")
}

func TestContradictionEqViolatesContains(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name = "Alice" AND name contains "xyz"`, "contradiction")
}

func TestRedundantEqWithContains(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name = "Alice" AND name contains "lic"`, "redundant")
}

func TestRedundantStartsBeforeEq(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name starts "Al" AND name = "Alice"`, "redundant")
}

func TestRedundantEndsBeforeEq(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name ends "ice" AND name = "Alice"`, "redundant")
}

func TestRedundantContainsBeforeEq(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name contains "lic" AND name = "Alice"`, "redundant")
}

func TestNoContradictionEqAndPatternDifferentFields(t *testing.T) {
	t.Parallel()

	mustParse(t, `name = "Alice" AND email starts "alice@"`)
}

func TestNoContradictionEqAndPatternInOrBranches(t *testing.T) {
	t.Parallel()

	mustParse(t, `name = "Alice" OR name starts "Bob"`)
}

// Validation — starts/ends/contains in separate OR branches are independent
func TestNoContradictionStartsInOrBranches(t *testing.T) {
	t.Parallel()

	mustParse(t, `name starts "foo" OR name starts "bar"`)
}

func TestNoContradictionEndsInOrBranches(t *testing.T) {
	t.Parallel()

	mustParse(t, `name ends "foo" OR name ends "bar"`)
}

// Validation — starts/ends/contains with different paths don't interact
func TestNoContradictionStartsDifferentPaths(t *testing.T) {
	t.Parallel()

	mustParse(t, `name starts "foo" AND email starts "bar"`)
}

// keywords starts/ends/contains are reserved (case-sensitive)
func TestCaseSensitiveStartsKeyword(t *testing.T) {
	t.Parallel()

	assertError(t, `name Starts "Al"`)
}

func TestCaseSensitiveEndsKeyword(t *testing.T) {
	t.Parallel()

	assertError(t, `name Ends "ice"`)
}

func TestCaseSensitiveContainsKeyword(t *testing.T) {
	t.Parallel()

	assertError(t, `name Contains "x"`)
}

// condKey — full type-prefix coverage
func TestCondKeyStringValue(t *testing.T) {
	t.Parallel()

	c := Condition{
		Path:     []PathSegment{{Key: "status"}},
		Operator: "=",
		Value:    "active",
	}
	require.Equal(t, "\x00k6:status|=|s:\"active\"", condKey(c))
}

func TestCondKeyBoolValue(t *testing.T) {
	t.Parallel()

	c := Condition{
		Path:     []PathSegment{{Key: "active"}},
		Operator: "=",
		Value:    true,
	}
	require.Equal(t, "\x00k6:active|=|b:true", condKey(c))
}

func TestCondKeyNilValue(t *testing.T) {
	t.Parallel()

	c := Condition{
		Path:     []PathSegment{{Key: "x"}},
		Operator: "present",
		Value:    nil,
	}
	require.Equal(t, "\x00k1:x|present|nil", condKey(c))
}

func TestCondKeyStringVsNumberNoCollision(t *testing.T) {
	t.Parallel()

	cs := Condition{Path: []PathSegment{{Key: "v"}}, Operator: "=", Value: "1"}
	cn := Condition{Path: []PathSegment{{Key: "v"}}, Operator: "=", Value: 1.0}
	require.NotEqual(t, condKey(cs), condKey(cn), "condKey collision: string %q and number %g should differ", "1", 1.0)
}

// mergeInto — OR parent receiving a multi-condition AND child
func TestMergeIntoOrParentAndChildNested(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `a = 1 AND b = 2 OR c = 3`, "cannot mix AND and OR")
	f := mustParse(t, `(a = 1 AND b = 2) OR c = 3`)
	assertGroup(t, f.Root, "OR", 1, 1)
	assertGroup(t, f.Root.Groups[0], "AND", 2, 0)
}

// mergeInto — AND parent receiving a single-condition AND child (unwrap)
func TestMergeIntoAndParentSingleCondUnwrapped(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `(age > 18) AND active = true`)
	assertGroup(t, f.Root, "AND", 2, 0)
}

// checkIncludesNotIncludes — type-prefix prevents cross-type collisions
func TestIncludesNotIncludesStringVsNumberNoContradiction(t *testing.T) {
	t.Parallel()

	mustParse(t, `tags includes "5" AND tags not includes 5`)
}

// Validation — duplicate detection: starts/ends/contains across OR branches
func TestDuplicateContainsInOr(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name contains "li" OR name contains "li"`, "duplicate")
}

// pathSegmentsToString — first segment has no leading dot
func TestPathSegmentsToStringNoLeadingDot(t *testing.T) {
	t.Parallel()

	segs := []PathSegment{{Key: "name"}}
	require.Equal(t, "name", pathSegmentsToString(segs))
}

// Lexer — number immediately followed by a non-digit dot is not fractional
func TestLexerNumberDotNotFractional(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "orders[0].count = 42")
	assertCond(t, f.Root.Conditions[0], "=", 42.0)
}

// Parser — boolean ordering operators produce an error
func TestErrorBoolGt(t *testing.T) {
	t.Parallel()

	assertError(t, "active > true")
}

func TestErrorBoolLt(t *testing.T) {
	t.Parallel()

	assertError(t, "active < false")
}

func TestErrorBoolGte(t *testing.T) {
	t.Parallel()

	assertError(t, "active >= true")
}

func TestErrorBoolLte(t *testing.T) {
	t.Parallel()

	assertError(t, "active <= false")
}

// Parser — string ordering operators produce an error.
// Ordering operators apply to numbers and dates only (spec §5.1, §11), and compileOrderingComparison relies on
// the parser never producing another operand type for them, yet a string is accepted and the condition silently
// compiles to always false.
func TestErrorStringOrdering(t *testing.T) {
	t.Parallel()

	for _, expr := range []string{`name > "a"`, `name < "a"`, `name >= "a"`, `name <= "a"`} {
		_, err := Parse(expr)
		require.Error(t, err, "Parse(%q)", expr)
	}
}

// Validation — contradiction: numeric eq at open boundary (both sides)
func TestRedundantNumericEqMatchesClosedLo(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 10 AND age >= 10", "redundant")
}

func TestRedundantNumericEqMatchesClosedHi(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 10 AND age <= 10", "redundant")
}

// Validation — deep OR tree: each branch is checked independently
func TestContradictionInSecondOrBranch(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `age > 18 OR (x present AND x not present)`, "contradiction")
}

// Large valid expression from the spec quick-reference
func TestSpecQuickReferenceAllOperators(t *testing.T) {
	t.Parallel()

	mustParse(t, `age >= 18 AND age <= 65 AND name != "Bot" AND active = true AND profile.avatar present AND roles includes "member" AND roles not includes "banned"`)
}

func TestSpecQuickReferenceMultiBranchOr(t *testing.T) {
	t.Parallel()

	mustParse(t, `(age > 18 AND city = "Paris") OR (age > 21 AND city = "London") OR (age > 25 AND city = "Berlin")`)
}

// Bug fix: array index must be a bare integer — no decimal point
func TestErrorArrayIndexFloatLiteral(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `items[1.0].name = "x"`, "non-negative integer")
}

func TestErrorArrayIndexFloatNonWhole(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `items[1.5] present`, "non-negative integer")
}

func TestErrorArrayIndexNegative(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `items[-1] present`, "non-negative integer")
}

func TestValidArrayIndexZeroNoDot(t *testing.T) { mustParse(t, `items[0] present`) }

func TestValidArrayIndexOneNoDot(t *testing.T) { mustParse(t, `items[1] present`) }

func TestValidArrayIndexLargeNoDot(t *testing.T) {
	t.Parallel()

	mustParse(t, `items[999] present`)
}

// Bug fix: numeric bound tightening — stricter bound must always win
func TestContradictionGtThenGteWithLte(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age > 10 AND age >= 10 AND age <= 10", "impossible numeric range")
}

func TestContradictionLtThenLteWithGte(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age < 10 AND age <= 10 AND age >= 10", "impossible numeric range")
}

func TestContradictionGtThenGteEqAtBoundary(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age > 10 AND age >= 10 AND age = 10", "outside its own range constraints")
}

func TestContradictionLtThenLteEqAtBoundary(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age < 10 AND age <= 10 AND age = 10", "outside its own range constraints")
}

func TestContradictionGteThenGtWithLte(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age >= 10 AND age > 10 AND age <= 10", "impossible numeric range")
}

func TestContradictionLteThenLtWithGte(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age <= 10 AND age < 10 AND age >= 10", "impossible numeric range")
}

func TestRedundantGtAndGteSameValue(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age > 10 AND age >= 10", "redundant")
}

func TestRedundantLtAndLteSameValue(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age < 10 AND age <= 10", "redundant")
}

func TestRedundantGtGteOpenRange(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age > 10 AND age >= 10 AND age < 20", "redundant")
}

func TestRedundantLtLteOpenRange(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age < 10 AND age <= 10 AND age > 0", "redundant")
}

func TestRedundantGtWinsOverWiderGte(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age > 10 AND age >= 5 AND age < 20", "redundant")
}

func TestRedundantLtWinsOverWiderLte(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age < 10 AND age <= 20 AND age > 0", "redundant")
}

func TestRedundantEqInsideGtGteRange(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 15 AND age > 10 AND age >= 10", "redundant")
}

func TestRedundantEqInsideLtLteRange(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age = 5 AND age < 10 AND age <= 10", "redundant")
}

// Additional numeric range edge cases not previously covered
func TestContradictionEqAtStrictLo(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age > 10 AND age = 10", "outside its own range constraints")
}

func TestContradictionEqAtStrictHi(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age < 10 AND age = 10", "outside its own range constraints")
}

func TestRedundantEqAtClosedLoBoundary(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age >= 10 AND age = 10", "redundant")
}

func TestRedundantEqAtClosedHiBoundary(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, "age <= 10 AND age = 10", "redundant")
}

// String-pattern contradiction coverage
func TestRedundantEqAndStartsSameField(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name = "Alice" AND name starts "Al"`, "redundant")
}

func TestRedundantEqAndEndsSameField(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name = "Alice" AND name ends "ice"`, "redundant")
}

func TestRedundantEqAndContainsSameField(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name = "Alice" AND name contains "lic"`, "redundant")
}

func TestValidEqAndPatternOnDifferentFields(t *testing.T) {
	t.Parallel()

	mustParse(t, `name = "Alice" AND city starts "Par"`)
}

func TestValidEqAndPatternInOrBranches(t *testing.T) {
	t.Parallel()

	mustParse(t, `name = "Alice" OR name starts "Bob"`)
}

func TestRedundantTwoStartsOneIsPrefixOfOther(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name starts "foo" AND name starts "foobar"`, "redundant")
}

func TestRedundantStartsEmptyAndNonEmpty(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name starts "" AND name starts "Al"`, "redundant")
}

func TestRedundantTwoEndsOneIsSuffixOfOther(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `name ends "bar" AND name ends "foobar"`, "redundant")
}

func TestDateParse_DateOnlyLeapYearFebruary29Valid(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2024-02-29")
	require.NoError(t, err, "2024 is a leap year; Feb 29 should be valid")
}

func TestDateParse_NonLeapYearFebruary29Invalid(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-02-29")
	require.Error(t, err, "2025 is not a leap year; Feb 29 should be rejected")
}

func TestDateParse_CenturyNonLeapYearFebruary29Invalid(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("1900-02-29")
	require.Error(t, err, "1900 is not a leap year despite being divisible by 4")
}

func TestDateParse_QuadricentennialLeapYearValid(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2000-02-29")
	require.NoError(t, err, "2000 is a leap year (divisible by 400)")
}

func TestDateParse_MonthZeroInvalid(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-00-15")
	require.Error(t, err)
}

func TestDateParse_DayZeroInvalid(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-00")
	require.Error(t, err)
}

func TestDateParse_April31Invalid(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-04-31")
	require.Error(t, err, "April has 30 days")
}

func TestDateParse_FractionalSecondsAllPrecisions(t *testing.T) {
	t.Parallel()

	cases := []string{
		"2025-01-01T12:00:00.5Z",
		"2025-01-01T12:00:00.123Z",
		"2025-01-01T12:00:00.123456Z",
		"2025-01-01T12:00:00.123456789Z",
	}
	for _, raw := range cases {
		_, err := parseDateLiteral(raw)
		require.NoError(t, err, "expected %q to be a valid fractional-second datetime", raw)
	}
}

func TestDateParse_TrailingGarbageAfterValidDateRejected(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T12:00:00garbage")
	require.Error(t, err)
}

func TestDateParse_MissingSecondsRejected(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T12:00")
	require.Error(t, err)
}

func TestDateParse_NegativeOffsetValid(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T12:00:00-05:00")
	require.NoError(t, err)
}

func TestDateParse_MaxRealisticOffsetsValid(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{
		"2025-01-01T12:00:00-12:00",
		"2025-01-01T12:00:00+14:00",
	} {
		_, err := parseDateLiteral(raw)
		require.NoError(t, err, "expected %q (a real-world offset extreme) to be valid", raw)
	}
}

// Date type — equality and ordering via Apply
func TestDateApply_EqualityAcrossOffsetsSameInstant(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01T10:00:00Z`,
		`{"created_at":"2025-01-01T12:00:00+02:00"}`, true)
}

func TestDateApply_OrderingAcrossOffsets(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at < 2025-01-01T12:00:00+02:00`,
		`{"created_at":"2025-01-01T09:00:00Z"}`, true)
	assertMatch(t, `created_at < 2025-01-01T12:00:00+02:00`,
		`{"created_at":"2025-01-01T11:00:00Z"}`, false)
}

func TestDateApply_DateOnlyLiteralMatchesAnyTimeOfDay(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01`, `{"created_at":"2025-01-01T00:00:00Z"}`, true)
	assertMatch(t, `created_at = 2025-01-01`, `{"created_at":"2025-01-01T12:00:00Z"}`, true)
	assertMatch(t, `created_at = 2025-01-01`, `{"created_at":"2025-01-01T23:59:59.999999999Z"}`, true)
	assertMatch(t, `created_at = 2025-01-01`, `{"created_at":"2025-01-02T00:00:00Z"}`, false)
}

func TestDateApply_DateOnlyGreaterThanMeansNextCalendarDay(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at > 2025-01-01`, `{"created_at":"2025-01-01T23:59:59Z"}`, false)
	assertMatch(t, `created_at > 2025-01-01`, `{"created_at":"2025-01-02T00:00:00Z"}`, true)
}

func TestDateApply_DocumentSideDateOnlyAgainstFullDatetimeLiteral(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01T00:00:00Z`, `{"created_at":"2025-01-01"}`, true)
	assertMatch(t, `created_at = 2025-01-01T15:30:00Z`, `{"created_at":"2025-01-01"}`, true)
	assertMatch(t, `created_at = 2025-01-02T00:00:00Z`, `{"created_at":"2025-01-01"}`, false)
}

func TestDateApply_NotEqualOnMissingFieldIsFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at != 2025-01-01`, `{}`, false)
}

func TestDateApply_NotEqualOnNonDateStringIsFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at != 2025-01-01`, `{"created_at":"not a date"}`, false)
}

func TestDateApply_OrderingAgainstNonDateStringIsFalse(t *testing.T) {
	t.Parallel()

	for _, op := range []string{">", "<", ">=", "<="} {
		assertMatch(t, `created_at `+op+` 2025-01-01`, `{"created_at":"not a date"}`, false)
	}
}

func TestDateApply_OrderingAgainstNumberFieldIsFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at > 2025-01-01`, `{"created_at":1735689600}`, false)
}

func TestDateApply_IncludesSkipsNonDateElementsWithoutAborting(t *testing.T) {
	t.Parallel()

	assertMatch(t, `reminders includes 2025-01-01`,
		`{"reminders":["not a date","2025-01-01T08:00:00Z"]}`, true)
}

func TestDateApply_NotIncludesTrueWhenNoElementMatches(t *testing.T) {
	t.Parallel()

	assertMatch(t, `reminders not includes 2025-01-01`,
		`{"reminders":["not a date","2025-03-01T08:00:00Z"]}`, true)
}

func TestDateApply_NotIncludesFalseWhenOneElementMatches(t *testing.T) {
	t.Parallel()

	assertMatch(t, `reminders not includes 2025-01-01`,
		`{"reminders":["2025-01-01T08:00:00Z","2025-03-01T08:00:00Z"]}`, false)
}

func TestDateApply_FanOutDateComparison(t *testing.T) {
	t.Parallel()

	assertMatch(t, `events[].at > 2025-06-01`,
		`{"events":[{"at":"2025-01-01"},{"at":"2025-12-01"}]}`, true)
	assertMatch(t, `events[].at > 2025-06-01`,
		`{"events":[{"at":"2025-01-01"},{"at":"2025-02-01"}]}`, false)
}

// Date type — boundary conditions
func TestDateApply_GteAtExactBoundaryMatches(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at >= 2025-01-01T12:00:00Z`, `{"created_at":"2025-01-01T12:00:00Z"}`, true)
}

func TestDateApply_LteAtExactBoundaryMatches(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at <= 2025-01-01T12:00:00Z`, `{"created_at":"2025-01-01T12:00:00Z"}`, true)
}

func TestDateApply_GtAtExactBoundaryFails(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at > 2025-01-01T12:00:00Z`, `{"created_at":"2025-01-01T12:00:00Z"}`, false)
}

func TestDateApply_LtAtExactBoundaryFails(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at < 2025-01-01T12:00:00Z`, `{"created_at":"2025-01-01T12:00:00Z"}`, false)
}

func TestDateApply_NanosecondPrecisionBoundary(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at > 2025-01-01T12:00:00.000000001Z`,
		`{"created_at":"2025-01-01T12:00:00.000000002Z"}`, true)
	assertMatch(t, `created_at > 2025-01-01T12:00:00.000000002Z`,
		`{"created_at":"2025-01-01T12:00:00.000000001Z"}`, false)
}

// within / not_within — duration magnitude overflow (bug report #1 — FIXED)
func TestWithinParse_MagnitudeJustBelowOverflowThresholdStaysPositive(t *testing.T) {
	t.Parallel()

	f, err := Parse(`created_at within 2562047 hours`)
	require.NoError(t, err)
	wv := f.Root.Conditions[0].Value.(WithinValue)
	require.Greater(t, wv.Duration, time.Duration(0),
		"a magnitude just below the int64-nanosecond overflow threshold should still produce a positive Duration")
}

func TestWithinParse_MagnitudeAtOverflowThresholdIsRejected(t *testing.T) {
	t.Parallel()

	_, err := Parse(`created_at within 2562048 hours`)
	require.Error(t, err, "a magnitude that would overflow time.Duration must be rejected at parse time")
	require.Contains(t, err.Error(), "too large a duration")
}

func TestWithinParse_HugeOverflowingMagnitudeIsRejectedNotSilentlyWrapped(t *testing.T) {
	t.Parallel()

	_, err := Parse(`created_at within 999999999999 hours`)
	require.Error(t, err)
	require.Contains(t, err.Error(), "too large a duration")
}

func TestWithinParse_OverflowingMagnitudeRejectedForMinutesAndSeconds(t *testing.T) {
	t.Parallel()

	_, errMinutes := Parse(`created_at within 999999999999999 minutes`)
	require.Error(t, errMinutes)
	require.Contains(t, errMinutes.Error(), "too large a duration")

	_, errSeconds := Parse(`created_at within 99999999999999999 seconds`)
	require.Error(t, errSeconds)
	require.Contains(t, errSeconds.Error(), "too large a duration")
}

func TestWithinParse_VeryLargeButNonOverflowingMagnitudeForSecondsIsFine(t *testing.T) {
	t.Parallel()

	f, err := Parse(`created_at within 1000000 seconds`)
	require.NoError(t, err)
	wv := f.Root.Conditions[0].Value.(WithinValue)
	require.Equal(t, 1000000*time.Second, wv.Duration)
}

func TestWithinParse_MaxInt64NanosecondsRoughlyMatchesDocumentedThreshold(t *testing.T) {
	t.Parallel()

	maxHours := float64(math.MaxInt64) / float64(time.Hour)
	require.InDelta(t, 2562047.788, maxHours, 0.001)
}

func TestWithinParse_OverflowErrorPointsAtTheNumberToken(t *testing.T) {
	t.Parallel()

	_, err := Parse(`created_at within 999999999999 hours`)
	require.Error(t, err)
	require.Contains(t, err.Error(), "999999999999 hours")
	require.Contains(t, err.Error(), "^", "expected a caret pointing at the offending token")
}

// within / not_within — contradiction detection (bug report #2 — FIXED)
func TestWithinValidate_SameDurationContradictionIsRejected(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at within 24 hours AND created_at not within 24 hours`, "contradiction")
}

func TestWithinValidate_SameDurationDifferentUnitsContradictionIsRejected(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at within 60 minutes AND created_at not within 1 hours`, "contradiction")
}

func TestWithinValidate_ReversedOperatorOrderStillContradicts(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at not within 24 hours AND created_at within 24 hours`, "contradiction")
}

func TestWithinValidate_ContradictionDetectedAcrossFanOutPath(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `events[].at within 2 hours AND events[].at not within 2 hours`, "contradiction")
}

func TestWithinValidate_ContradictionMessageUsesHoursWhenWholeHours(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at within 2 hours AND created_at not within 2 hours`, "2 hours")
}

func TestWithinValidate_ContradictionMessageUsesMinutesWhenNotWholeHours(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at within 90 minutes AND created_at not within 90 minutes`, "90 minutes")
}

func TestWithinValidate_ContradictionMessageUsesSecondsWhenNotWholeMinutes(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at within 90 seconds AND created_at not within 90 seconds`, "90 seconds")
}

// a date within 1 hour of the evaluation time is within 24 hours of it as well
func TestWithinValidate_SubsetDurationContradiction(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at within 1 hours AND created_at not within 24 hours`, "contradiction")
	assertErrorContains(t, `created_at not within 60 minutes AND created_at within 30 minutes`, "contradiction")
	mustParse(t, `created_at within 24 hours AND created_at not within 1 hours`)
}

func TestWithinValidate_DifferentDurationsOnSamePathAreRedundant(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at within 1 hours AND created_at within 24 hours`, "redundant")
	assertErrorContains(t, `created_at not within 1 hours AND created_at not within 24 hours`, "redundant")
}

func TestWithinValidate_DifferentPathsNeverContradict(t *testing.T) {
	t.Parallel()

	_, err := Parse(`created_at within 24 hours AND updated_at not within 24 hours`)
	require.NoError(t, err)
}

func TestWithinValidate_WithinAndNotWithinDifferentPathsCoexist(t *testing.T) {
	t.Parallel()

	_, err := Parse(`a within 2 hours AND b not within 2 hours AND a not within 1 hours AND b within 3 hours`)
	require.NoError(t, err, "interleaved within/not_within across two unrelated paths should never be flagged")
}

func TestWithinValidate_SamePathSameDurationSameOperatorIsDuplicateNotContradiction(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at within 24 hours AND created_at within 24 hours`, "duplicate")
}

func TestWithinValidate_WithinNotContradictedByUnrelatedOperatorOnSamePath(t *testing.T) {
	t.Parallel()

	_, err := Parse(`created_at > 2025-01-01 AND created_at within 24 hours`)
	require.NoError(t, err)
}

// WithinValue.String() — fractional duration rendering (bug report #3 — FIXED)
func TestWithinValue_StringRenderingFractionalHours(t *testing.T) {
	t.Parallel()

	got := WithinValue{Duration: 90 * time.Minute, Unit: "hours"}.String()
	require.Equal(t, "1.5 hours", got)
}

func TestWithinValue_StringRenderingFractionalMinutes(t *testing.T) {
	t.Parallel()

	got := WithinValue{Duration: 90*time.Minute + 30*time.Second, Unit: "minutes"}.String()
	require.Equal(t, "90.5 minutes", got)
}

func TestWithinValue_StringRenderingFractionalSeconds(t *testing.T) {
	t.Parallel()

	got := WithinValue{Duration: 1500 * time.Millisecond, Unit: "seconds"}.String()
	require.Equal(t, "1.5 seconds", got)
}

func TestWithinParse_FractionalMagnitudeParsesWithoutError(t *testing.T) {
	t.Parallel()

	f, err := Parse(`created_at within 1.5 hours`)
	require.NoError(t, err)
	wv := f.Root.Conditions[0].Value.(WithinValue)
	require.Equal(t, 90*time.Minute, wv.Duration, "the underlying Duration is computed correctly")
}

func TestWithinApply_FractionalMagnitudeMatchesCorrectly(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 1.5 hours`,
		`{"created_at":"2025-01-01T10:40:00Z"}`, now, true)
	assertMatchAt(t, `created_at within 1.5 hours`,
		`{"created_at":"2025-01-01T10:20:00Z"}`, now, false)
}

func TestWithinParse_FractionalMagnitudeRoundTripsThroughConditionString(t *testing.T) {
	t.Parallel()

	f, err := Parse(`created_at within 1.5 hours`)
	require.NoError(t, err)
	require.Equal(t, `created_at within 1.5 hours`, f.Root.Conditions[0].String())

	f2, err := Parse(`created_at not within 90.5 minutes`)
	require.NoError(t, err)
	require.Equal(t, `created_at not within 90.5 minutes`, f2.Root.Conditions[0].String())
}

func TestWithinValue_StringRenderingWholeNumbersUnaffected(t *testing.T) {
	t.Parallel()

	require.Equal(t, "2 hours", WithinValue{Duration: 2 * time.Hour, Unit: "hours"}.String())
	require.Equal(t, "24 hours", WithinValue{Duration: 24 * time.Hour, Unit: "hours"}.String())
	require.Equal(t, "30 minutes", WithinValue{Duration: 30 * time.Minute, Unit: "minutes"}.String())
	require.Equal(t, "10 seconds", WithinValue{Duration: 10 * time.Second, Unit: "seconds"}.String())
	require.Equal(t, "0 hours", WithinValue{Duration: 0, Unit: "hours"}.String())
}

// within / not_within — additional Apply-level edge cases
func TestWithinApply_ZeroDurationOnlyMatchesExactInstant(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 0 seconds`, `{"created_at":"2025-01-01T12:00:00Z"}`, now, true)
	assertMatchAt(t, `created_at within 0 seconds`, `{"created_at":"2025-01-01T12:00:00.000000001Z"}`, now, false)
	assertMatchAt(t, `created_at within 0 seconds`, `{"created_at":"2025-01-01T11:59:59.999999999Z"}`, now, false)
}

func TestNotWithinApply_ZeroDurationMatchesEverythingExceptExactInstant(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at not within 0 seconds`, `{"created_at":"2025-01-01T12:00:00Z"}`, now, false)
	assertMatchAt(t, `created_at not within 0 seconds`, `{"created_at":"2025-01-01T12:00:00.000000001Z"}`, now, true)
}

func TestWithinApply_InvalidInputTypeNumberFieldNeverMatches(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 24 hours`, `{"created_at":1735732800}`, now, false)
	assertMatchAt(t, `created_at not within 24 hours`, `{"created_at":1735732800}`, now, true)
}

func TestWithinApply_InvalidInputTypeBoolFieldNeverMatches(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 24 hours`, `{"created_at":true}`, now, false)
	assertMatchAt(t, `created_at not within 24 hours`, `{"created_at":true}`, now, true)
}

func TestWithinApply_InvalidInputTypeArrayFieldNeverMatches(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 24 hours`, `{"created_at":["2025-01-01T12:00:00Z"]}`, now, false)
}

func TestWithinApply_InvalidInputTypeObjectFieldNeverMatches(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 24 hours`, `{"created_at":{"nested":"2025-01-01T12:00:00Z"}}`, now, false)
}

func TestWithinApply_EmptyStringFieldNeverMatches(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 24 hours`, `{"created_at":""}`, now, false)
	assertMatchAt(t, `created_at not within 24 hours`, `{"created_at":""}`, now, true)
}

func TestWithinApply_NullFieldNeverMatches(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 24 hours`, `{"created_at":null}`, now, false)
	assertMatchAt(t, `created_at not within 24 hours`, `{"created_at":null}`, now, true)
}

func TestWithinApply_DateOnlyDocumentValueComparedAtFullPrecision(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 12 hours`, `{"created_at":"2025-01-01"}`, now, true)
	assertMatchAt(t, `created_at within 11 hours`, `{"created_at":"2025-01-01"}`, now, false)
}

func TestWithinApply_FutureDocumentValueWithinWindow(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 1 hours`, `{"created_at":"2025-01-01T12:30:00Z"}`, now, true)
}

func TestWithinApply_DoubleFanOutWithWithin(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `groups[].events[].at within 1 hours`,
		`{"groups":[{"events":[{"at":"2025-01-01T08:00:00Z"}]},{"events":[{"at":"2025-01-01T11:30:00Z"}]}]}`,
		now, true)
	assertMatchAt(t, `groups[].events[].at within 1 hours`,
		`{"groups":[{"events":[{"at":"2025-01-01T08:00:00Z"}]},{"events":[{"at":"2025-01-01T08:30:00Z"}]}]}`,
		now, false)
}

func TestWithinApply_CombinedWithOrdinaryConditionAcrossAndGroup(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `status = "active" AND created_at within 1 hours`,
		`{"status":"active","created_at":"2025-01-01T11:30:00Z"}`, now, true)
	assertMatchAt(t, `status = "active" AND created_at within 1 hours`,
		`{"status":"inactive","created_at":"2025-01-01T11:30:00Z"}`, now, false)
}

func TestWithinApply_CombinedWithOrGroup(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `status = "archived" OR created_at within 1 hours`,
		`{"status":"draft","created_at":"2025-01-01T11:30:00Z"}`, now, true)
	assertMatchAt(t, `status = "archived" OR created_at within 1 hours`,
		`{"status":"draft","created_at":"2025-01-01T08:00:00Z"}`, now, false)
}

func TestWithinApply_SharedPrefixBucketWithMultipleWithinConditions(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t,
		`session.user.last_seen within 5 minutes AND session.user.created_at within 24 hours`,
		`{"session":{"user":{"last_seen":"2025-01-01T11:58:00Z","created_at":"2025-01-01T00:00:00Z"}}}`,
		now, true)
	assertMatchAt(t,
		`session.user.last_seen within 5 minutes AND session.user.created_at within 24 hours`,
		`{"session":{"user":{"last_seen":"2025-01-01T10:00:00Z","created_at":"2025-01-01T00:00:00Z"}}}`,
		now, false)
}

// evalStringPattern — defensive non-string want (bug report #8)
func TestEvalStringPatternNonStringWantDefensive(t *testing.T) {
	t.Parallel()

	pass, expected, actual, hasEA := evalStringPattern(startsWithForTest, 123.0, false, gjson.Parse(`{"a":"abc"}`).Get("a"))
	require.False(t, pass, "evalStringPattern with a non-string want should always be false")
	require.False(t, hasEA, "no Expected/Actual should be reported for this defensive fallback")
	require.Empty(t, expected)
	require.Empty(t, actual)
}

func TestEvalStringPatternNonStringWantDefensiveNegated(t *testing.T) {
	t.Parallel()

	pass, _, _, hasEA := evalStringPattern(startsWithForTest, 123.0, true, gjson.Parse(`{"a":"abc"}`).Get("a"))
	require.False(t, pass, "the negated form should also fail closed for a non-string want")
	require.False(t, hasEA)
}

func startsWithForTest(s, prefix string) bool {
	if len(prefix) > len(s) {
		return false
	}
	return s[:len(prefix)] == prefix
}

// Differential parity (Apply vs ApplyExplain) for the new cases above
func TestWithinDifferential_NearOverflowBoundaryDurationAgreesBetweenApplyAndExplain(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 2562047 hours`,
		`{"created_at":"2025-01-01T12:00:00Z"}`, now, true)
}

func TestWithinDifferential_FractionalDurationAgreesBetweenApplyAndExplain(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at not within 1.5 hours`,
		`{"created_at":"2025-01-01T09:00:00Z"}`, now, true)
}

func TestParse_Errors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		expr string
	}{
		{"empty expression", ``},
		{"only whitespace", `   `},
		{"missing operator", `age`},
		{"missing value", `age >`},
		{"missing value before and", `age > AND x = 1`},
		{"dangling and", `age > 1 AND`},
		{"dangling or", `age > 1 OR`},
		{"unclosed paren", `(age > 1`},
		{"unmatched closing paren", `age > 1)`},
		{"empty parens", `()`},
		{"unterminated string", `name = "abc`},
		{"mixed and or without parens", `a = 1 AND b = 2 OR c = 3`},
		{"lowercase keyword is not a keyword", `a = 1 and b = 2`},
		{"unclosed bracket", `items[0 > 1`},
		{"leading dot", `.name = "x"`},
		{"trailing dot", `name. = "x"`},
		{"double operator", `age >> 1`},
		{"keyword as value", `age = AND`},
		{"not without target", `name not "x"`},
		{"two values", `age > 1 2`},
		{"unexpected character", `age > 1 @`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := Parse(tt.expr)

			require.Error(t, err)
			require.Nil(t, f)
			require.NotEmpty(t, err.Error())
		})
	}
}

func TestParse_Error_ShowsSnippetWithCaret(t *testing.T) {
	t.Parallel()

	_, err := Parse(`age >`)

	require.Error(t, err)

	msg := err.Error()
	require.Contains(t, msg, "age >")
	require.Contains(t, msg, "^")

	lines := strings.Split(msg, "\n")
	var snippet, caret string
	for i, l := range lines {
		if strings.HasSuffix(l, "^") && i > 0 {
			snippet, caret = lines[i-1], l
		}
	}
	require.NotEmpty(t, caret, "no caret line in %q", msg)
	require.Contains(t, snippet, "age >")
	// the caret sits one column past the last character of the expression
	require.Len(t, caret, len(snippet)+1, "caret must point at the end of the expression")
}

func TestParse_Error_CaretLinesUpForNonASCII(t *testing.T) {
	t.Parallel()

	_, err := Parse(`näme >`)

	require.Error(t, err)

	lines := strings.Split(err.Error(), "\n")
	require.GreaterOrEqual(t, len(lines), 2)

	caret := lines[len(lines)-1]
	snippet := lines[len(lines)-2]
	// the caret is placed by rune, not by byte: it ends one column past the snippet
	require.Len(t, []rune(caret), len([]rune(snippet))+1)
}

func TestParse_Error_MentionsEndOfExpression(t *testing.T) {
	t.Parallel()

	_, err := Parse(`age >`)

	require.Error(t, err)
	require.Contains(t, err.Error(), "end of the expression")
}

func TestParse_Error_DescribesKeywords(t *testing.T) {
	t.Parallel()

	_, err := Parse(`age = AND`)

	require.Error(t, err)
	require.Contains(t, err.Error(), "AND")
}

func TestParse_Error_MixingAndOrRequiresParentheses(t *testing.T) {
	t.Parallel()

	_, err := Parse(`a = 1 AND b = 2 OR c = 3`)

	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "paren")
}

func TestParse_Success_ReturnsNonNilFilterWithRawExpression(t *testing.T) {
	t.Parallel()

	expr := `name = "Alice" AND age >= 18`

	f, err := Parse(expr)

	require.NoError(t, err)
	require.NotNil(t, f)
	require.Equal(t, expr, f.Raw)
}

func TestParse_Success_ParenthesesAllowMixedConnectives(t *testing.T) {
	t.Parallel()

	f, err := Parse(`(a = 1 OR b = 2) AND c = 3`)

	require.NoError(t, err)
	require.NotNil(t, f)
}

func TestParse_Rejects_DuplicateConditions(t *testing.T) {
	t.Parallel()

	f, err := Parse(`a = 1 AND a = 1`)

	require.Error(t, err)
	require.Nil(t, f)
}

func TestParse_Rejects_DuplicateConditionsAcrossOrBranches(t *testing.T) {
	t.Parallel()

	f, err := Parse(`(a = 1 AND b = 2) OR (a = 1 AND c = 3)`)

	require.Error(t, err)
	require.Nil(t, f)
}

func TestParse_Rejects_Contradictions(t *testing.T) {
	t.Parallel()

	for _, expr := range []string{
		`x present AND x not present`,
		`age > 50 AND age < 10`,
	} {
		t.Run(expr, func(t *testing.T) {
			f, err := Parse(expr)

			require.Error(t, err)
			require.Nil(t, f)
		})
	}
}

func TestParse_OrBranchesAreNotCheckedAgainstEachOther(t *testing.T) {
	t.Parallel()

	f, err := Parse(`x present OR y not present`)

	require.NoError(t, err)
	require.NotNil(t, f)
}

// parsePath — bare trailing fan-out before an operator
func TestTrailingFanOutBeforeOperatorIsError(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `orders[] = 1`, `must be followed by ".field"`)
}

func TestTrailingFanOutBeforePresentIsError(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `orders[] present`, `must be followed by ".field"`)
}

// parseWithinValue — a number too large to be a float64
func TestWithinNumberOutOfFloatRangeIsError(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at within 1`+strings.Repeat("0", 400)+` hours`, "doesn't look like a valid number")
}

// CONTRADICTION — fan-out paths
func TestContradictionFanOutIncludesNotIncludes(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `orders[].tags includes "a" AND orders[].tags not includes "a"`, "contradiction")
}

func TestContradictionFanOutStartsNotStartsSameValue(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `orders[].name starts "a" AND orders[].name not starts "a"`, "contradiction")
}

func TestValidFanOutNonOverlappingStarts(t *testing.T) {
	t.Parallel()

	// each prefix may be satisfied by a different element
	mustParse(t, `orders[].name starts "ab" AND orders[].name starts "cd"`)
}

func TestValidFanOutEqualsAndStarts(t *testing.T) {
	t.Parallel()

	// on a fan-out, '=' does not make a 'starts' on another element redundant
	mustParse(t, `orders[].name = "x" AND orders[].name starts "y"`)
}

func TestValidFanOutEqualsDifferentValues(t *testing.T) {
	t.Parallel()

	// each condition may be satisfied by a different element
	mustParse(t, `orders[].status = "a" AND orders[].status = "b"`)
}

// CONTRADICTION — dates: bound tie-breaking and ignored operators
func TestContradictionDateGteThenGtSameInstantWithLt(t *testing.T) {
	t.Parallel()

	// the strict lower bound must win the tie with the inclusive one, making the range empty
	assertErrorContains(t,
		`d >= 2025-01-01T10:00:00Z AND d > 2025-01-01T10:00:00Z AND d <= 2025-01-01T10:00:00Z`,
		"contradiction")
}

func TestContradictionDateLteThenLtSameInstantWithGte(t *testing.T) {
	t.Parallel()

	assertErrorContains(t,
		`d <= 2025-01-01T10:00:00Z AND d < 2025-01-01T10:00:00Z AND d >= 2025-01-01T10:00:00Z`,
		"contradiction")
}

func TestValidDateNeqIsIgnoredByRangeCheck(t *testing.T) {
	t.Parallel()

	mustParse(t, `d != 2025-01-01 AND d > 2024-01-01`)
}

// CONTRADICTION — includes datetime vs not includes its day
func TestContradictionIncludesDatetimeNotIncludesItsDay(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `ts includes 2025-01-01T10:00:00Z AND ts not includes 2025-01-01`, "contradiction")
}

func TestValidIncludesDayNotIncludesDatetime(t *testing.T) {
	t.Parallel()

	// another element on that day can satisfy the include
	mustParse(t, `ts includes 2025-01-01 AND ts not includes 2025-01-01T10:00:00Z`)
}

func TestValidIncludesDatetimeNotIncludesOtherDay(t *testing.T) {
	t.Parallel()

	mustParse(t, `ts includes 2025-01-01T10:00:00Z AND ts not includes 2025-01-02`)
}

// validate — nested AND groups share one contradiction scope
func TestValidateNestedAndGroupContradiction(t *testing.T) {
	t.Parallel()

	path := []PathSegment{{Key: "age"}}
	f := Filter{Root: Group{
		Logic:      "AND",
		Conditions: []Condition{{Path: path, Operator: ">", Value: 30.0}},
		Groups: []Group{{
			Logic:      "AND",
			Conditions: []Condition{{Path: path, Operator: "<", Value: 10.0}},
		}},
	}}
	err := validate(f)
	require.Error(t, err)
	require.Contains(t, err.Error(), "contradiction")
}

func TestValidateNestedOrGroupIsNotMergedIntoParentScope(t *testing.T) {
	t.Parallel()

	path := []PathSegment{{Key: "age"}}
	f := Filter{Root: Group{
		Logic:      "AND",
		Conditions: []Condition{{Path: path, Operator: ">", Value: 30.0}},
		Groups: []Group{{
			Logic: "OR",
			Conditions: []Condition{
				{Path: path, Operator: "<", Value: 10.0},
				{Path: []PathSegment{{Key: "name"}}, Operator: "=", Value: "x"},
			},
		}},
	}}
	// the branches aren't checked against each other, but each must be possible together with the parent scope
	require.ErrorContains(t, validate(f), "never matches")
	f.Root.Groups[0].Conditions[0].Value = 40.0
	require.NoError(t, validate(f))
}

func TestRedundantDateOnlyLowerBounds(t *testing.T) {
	t.Parallel()

	// an interval without an upper bound is never empty
	assertErrorContains(t, `d > 2024-01-01 AND d >= 2025-01-01T00:00:00Z`, "redundant")
}

func TestRedundantDateOnlyUpperBounds(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `d < 2024-01-01 AND d <= 2025-01-01T00:00:00Z`, "redundant")
}

// -0 and 0 are the same number (a document holding either matches both), yet the validation keys them apart
func TestContradictionEqNeqZeroAndNegativeZero(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x = 0 AND x != -0`, "contradiction")
}

func TestDuplicateZeroAndNegativeZero(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x = 0 OR x = -0`, "duplicate")
}

func TestContradictionIncludesNotIncludesZeroAndNegativeZero(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x includes 0 AND x not includes -0`, "contradiction")
}

// a pattern only matches a string, so a number or boolean '=' never satisfies it
func TestContradictionNonStringEqWithPattern(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x = 5 AND x starts "5"`, "contradiction")
	assertErrorContains(t, `x = true AND x contains "t"`, "contradiction")
}

// a date literal matches a string, "2025-01-01" among them
func TestValidDateEqWithPattern(t *testing.T) {
	t.Parallel()

	mustParse(t, `x = 2025-01-01 AND x ends "01"`)
}

// "-0" is a negative-signed literal: the grammar only allows a plain DIGIT run as an index
func TestErrorNegativeZeroIndex(t *testing.T) {
	t.Parallel()

	assertError(t, `orders[-0].price > 10`)
}

// the index fits in an int, but is parsed through a float64, which can't hold it exactly
func TestArrayIndexBeyondFloat64Precision(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `items[9007199254740993] present`)
	c := f.Root.Conditions[0]
	require.NotNil(t, c.Path[1].Index)
	require.Equal(t, 9007199254740993, *c.Path[1].Index)
}

func TestDistinctLargeIndexesAreNotDuplicates(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `items[9007199254740993] present AND items[9007199254740992] present`, "redundant")
}

// spec §7: same-logic chains are flattened so the tree is as shallow as possible
func TestParensNestedSameLogicIsFlattened(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `a = 1 AND (b = 2 AND (c = 3 OR d = 4))`)
	require.Equal(t, "AND", f.Root.Logic)
	require.Len(t, f.Root.Conditions, 2)
	require.Len(t, f.Root.Groups, 1)
	require.Equal(t, "OR", f.Root.Groups[0].Logic)

	f = mustParse(t, `a = 1 OR (b = 2 OR (c = 3 AND d = 4))`)
	require.Equal(t, "OR", f.Root.Logic)
	require.Len(t, f.Root.Conditions, 2)
	require.Len(t, f.Root.Groups, 1)
	require.Equal(t, "AND", f.Root.Groups[0].Logic)
}

// spec §5.2: HH, and a valid ±HH:MM offset
func TestErrorDateInvalidClockComponents(t *testing.T) {
	t.Parallel()

	assertError(t, `d = 2025-01-01T1:00:00Z`)
	assertError(t, `d = 2025-01-01T5:00:00`)
	assertError(t, `d = 2025-01-01T12:00:00+24:00`)
	assertError(t, `d = 2025-01-01T12:00:00+23:60`)
}

// 2.01 seconds is not representable as a float64, truncating the product loses a nanosecond
func TestWithinFractionalDurationIsExact(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `x within 2.01 seconds`)
	c := f.Root.Conditions[0]
	require.Equal(t, 2010*time.Millisecond, c.Value.(WithinValue).Duration)
	require.Equal(t, "x within 2.01 seconds", c.String())
}

func TestDuplicateWithinFractionalAcrossUnits(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x within 0.009 hours AND x within 0.54 minutes`, "duplicate")
}

// a NUL inside a quoted field name must not be taken for a segment separator
func TestQuotedKeyWithNULIsItsOwnPath(t *testing.T) {
	t.Parallel()

	mustParse(t, "\"a\x00[]\".x = 1 AND a[].x = 2")
	mustParse(t, "\"a\x00[]\".x = 1 AND a[].x = 1")
	mustParse(t, "\"a\x00k:b\".c = 1 AND a.\"b\x00k:c\" = 2")
}

// a datetime '=' pins the value to its UTC day, so a date-only '!=' of that same day can never hold,
// just as a datetime 'includes' contradicts a date-only 'not includes' of its day
func TestContradictionDatetimeEqualsAndDateOnlyNotEqualsSameDay(t *testing.T) {
	t.Parallel()

	mustParse(t, `d = 2025-01-01 AND d != 2025-01-01T12:00:00Z`)
	assertErrorContains(t, `d = 2025-01-01T12:00:00Z AND d != 2025-01-01`, "contradiction")
	assertErrorContains(t, `d = 2025-01-01T23:00:00-02:00 AND d != 2025-01-02`, "contradiction")
}

// every condition but 'not within' needs the field to exist
func TestContradictionConditionWithNotPresent(t *testing.T) {
	t.Parallel()

	for _, c := range []string{`= 1`, `!= 1`, `> 0`, `= "s"`, `starts "s"`, `not contains "s"`, `includes 1`, `not includes 1`, `= 2025-01-01`, `within 1 hours`} {
		assertErrorContains(t, `a `+c+` AND a not present`, "contradiction")
	}
	assertErrorContains(t, `a not within 1 hours AND a not present`, "redundant")
}

func TestContradictionConditionsNeedDifferentKinds(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x > 5 AND x starts "a"`, "contradiction")
	assertErrorContains(t, `x includes 1 AND x > 0`, "contradiction")
	assertErrorContains(t, `x > 2025-01-01 AND x > 5`, "contradiction")
	assertErrorContains(t, `x within 1 hours AND x includes 1`, "contradiction")
	assertErrorContains(t, `x not starts "a" AND x <= 3`, "contradiction")
}

func TestValidConditionsSharingAKind(t *testing.T) {
	t.Parallel()

	mustParse(t, `x > 2025-01-01 AND x starts "2025"`)
	mustParse(t, `x != "a" AND x starts "a"`)
	assertErrorContains(t, `x present AND x includes 1`, "redundant")
	mustParse(t, `x within 1 hours AND x != 2025-01-01`)
}

// an '=' with a string, number or boolean pins the value, which every other condition must match
func TestContradictionFixedValueFailsOtherCondition(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x = "s" AND x not starts "s"`, "contradiction")
	assertErrorContains(t, `x = "abc" AND x starts "z"`, "contradiction")
	assertErrorContains(t, `x = "abc" AND x not ends "c"`, "contradiction")
	assertErrorContains(t, `x = 5 AND x includes 5`, "contradiction")
	assertErrorContains(t, `x = "abc" AND x = 2025-01-01`, "contradiction")
	assertErrorContains(t, `x = "abc" AND x within 1 hours`, "contradiction")
	assertErrorContains(t, `x = "2025-01-01T12:00:00Z" AND x != 2025-01-01`, "contradiction")
}

func TestValidFixedValueMatchesOtherCondition(t *testing.T) {
	t.Parallel()

	// whether a fixed date is near the evaluation time is only known when the filter runs
	mustParse(t, `x = "2025-01-01T12:00:00Z" AND x within 1 hours`)
	mustParse(t, `x = "2025-01-01T12:00:00Z" AND x not within 1 hours`)
	// every other condition the fixed value satisfies adds nothing
	assertErrorContains(t, `x = "abc" AND x not starts "b"`, "redundant")
	assertErrorContains(t, `x = "2025-01-01T12:00:00Z" AND x = 2025-01-01`, "redundant")
	assertErrorContains(t, `x = "abc" AND x not within 1 hours`, "redundant")
	assertErrorContains(t, `x = 5 AND x != 4`, "redundant")
}

// a negated pattern can't hold when a positive one already guarantees its positive form
func TestContradictionImpliedPattern(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x starts "st" AND x not starts "s"`, "contradiction")
	assertErrorContains(t, `x ends "st" AND x not ends "t"`, "contradiction")
	assertErrorContains(t, `x starts "ab" AND x not contains "b"`, "contradiction")
	assertErrorContains(t, `x ends "ab" AND x not contains "a"`, "contradiction")
	assertErrorContains(t, `x contains "abc" AND x not contains "b"`, "contradiction")
}

func TestValidPatternNotImplied(t *testing.T) {
	t.Parallel()

	mustParse(t, `x starts "s" AND x not starts "st"`)
	mustParse(t, `x starts "ab" AND x not ends "b"`)
	mustParse(t, `x contains "ab" AND x not starts "a"`)
	mustParse(t, `x ends "ab" AND x not starts "a"`)
}

// a string element that is a date is matched by a date literal for that date as well
func TestContradictionIncludesStringMatchedByNotIncludesDate(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x includes "2025-01-01" AND x not includes 2025-01-01`, "contradiction")
	assertErrorContains(t, `x includes "2025-01-01T12:00:00Z" AND x not includes 2025-01-01`, "contradiction")
	mustParse(t, `x includes 2025-01-01 AND x not includes "2025-01-01"`)
	mustParse(t, `x includes "2025-01-01T12:00:00Z" AND x not includes 2025-01-02`)
}

// on a fan-out the element matching a positive condition must not match the positive form of a negated one
func TestContradictionFanOutElementMatchesNegatedCondition(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `o[].p = 1 AND o[].p not present`, "contradiction")
	assertErrorContains(t, `o[].p starts "ab" AND o[].p not starts "a"`, "contradiction")
	assertErrorContains(t, `o[].p = "s" AND o[].p not contains "s"`, "contradiction")
	assertErrorContains(t, `o[].p includes "2025-01-01" AND o[].p not includes 2025-01-01`, "contradiction")
}

func TestValidFanOutElementDoesNotMatchNegatedCondition(t *testing.T) {
	t.Parallel()

	mustParse(t, `o[].p = 1 AND o[].p not includes 1`)
	mustParse(t, `o[].p not starts "a" AND o[].p starts "b"`)
	mustParse(t, `o[].p = 1 AND o[].p not starts "1"`)
	mustParse(t, `o[].p > 5 AND o[].p starts "a"`)
}

func TestContradictionEmptyNegatedPattern(t *testing.T) {
	t.Parallel()

	// every string starts with, ends with and contains "", and a value that isn't a string fails the condition
	assertErrorContains(t, `x not starts ""`, "contradiction")
	assertErrorContains(t, `x not ends ""`, "contradiction")
	assertErrorContains(t, `x not contains ""`, "contradiction")
	assertErrorContains(t, `x not starts "" OR y = 1`, "contradiction")
}

func TestValidFanOutEmptyNegatedPattern(t *testing.T) {
	t.Parallel()

	// on a fan-out it means no element's value is a string, which an array of numbers satisfies
	mustParse(t, `o[].p not starts ""`)
}

func TestContradictionWithinInsideNotWithin(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x within 1 hours AND x not within 2 hours`, "contradiction")
	assertErrorContains(t, `x within 0 seconds AND x not within 1 seconds`, "contradiction")
}

func TestValidWithinWiderThanNotWithin(t *testing.T) {
	t.Parallel()

	mustParse(t, `x within 90 minutes AND x not within 1 hours`)
	mustParse(t, `x not within 2 hours AND x within 3 hours`)
}

func TestContradictionNotEqualsInCollapsedRange(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x >= 1 AND x <= 1 AND x != 1`, "contradiction")
	assertErrorContains(t, `x >= 2025-01-01T00:00:00Z AND x <= 2025-01-01T00:00:00Z AND x != 2025-01-01T00:00:00Z`, "contradiction")
	assertErrorContains(t, `x >= 2025-01-01 AND x <= 2025-01-01 AND x != 2025-01-01`, "contradiction")
	// no float64 lies between 1 and the next one up
	assertErrorContains(t, `x > 1 AND x < 1.0000000000000002`, "contradiction")
}

func TestValidNotEqualsInOpenRange(t *testing.T) {
	t.Parallel()

	mustParse(t, `x >= 1 AND x <= 1`)
	mustParse(t, `x >= 1 AND x < 2 AND x != 1`)
}

func TestContradictionNoOrBranchPossible(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x = 1 AND (x = 2 OR x = 3)`, "no document can match this filter")
}

func TestContradictionDeadOrBranch(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x = 1 AND (x = 2 OR y = 1)`, `"x = 2" can never be true together with the rest of the filter`)
}

func TestValidOrBranchesEachPossible(t *testing.T) {
	t.Parallel()

	mustParse(t, `(x = 1 OR y = 1) AND (x = 2 OR y = 2)`)
	mustParse(t, `x = 1 OR x != 1`)
}

func TestContradictionAcrossRelatedPaths(t *testing.T) {
	t.Parallel()

	for _, expr := range []string{
		`a not present AND a.b = 1`,
		`a = 1 AND a.b present`,
		`a includes 1 AND a.b = 1`,
		`o[0].p = 1 AND o[].p not present`,
		`a.b = 1 AND a[0] present`,
		`a."0" = 1 AND a[0] = 1`,
		`a[].b = 1 AND a not present`,
		`a not includes 1 AND a[0] = 1`,
		`a[].b = 1 AND a.b present`,
	} {
		assertErrorContains(t, expr, "contradiction")
	}
}

func TestValidUnrelatedSiblingPaths(t *testing.T) {
	t.Parallel()

	mustParse(t, `a.b present AND a.c present`)
	mustParse(t, `a[0] = 1 AND a[1] = 2`)
}

func TestRedundantConditionImpliedByRest(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x present AND x = 1`, `redundant condition: "x present"`)
	assertErrorContains(t, `x starts "a" AND x starts "ab"`, `redundant condition: "x starts \"a\""`)
	assertErrorContains(t, `a.b = 1 AND a present`, `redundant condition: "a present"`)
	assertErrorContains(t, `o[0].p = 1 AND o[].p present`, `redundant condition: "o[].p present"`)
	assertErrorContains(t, `x = 1 AND (x present OR y = 1)`, `redundant condition: "x present OR y = 1"`)
}

func TestRedundantOrBranchAbsorbed(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x present OR x = 1`, `redundant condition: "x = 1"`)
}

// conditions on unrelated top-level fields are checked apart, which must not hide what they share a field for
func TestContradictionDeadOrBranchAmongUnrelatedFields(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `a = 1 AND b = 2 AND (b = 3 OR c = 1) AND d present`, `"b = 3" can never be true together with the rest of the filter`)
	assertErrorContains(t, `(a = 1 OR b = 1) AND c = 1 AND (c present OR d = 1)`, `redundant condition: "c present OR d = 1"`)
	mustParse(t, `(a = 1 OR b = 1) AND (c = 1 OR d = 1) AND e present`)
}

func TestAlwaysTrueFilterIsRejected(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `x not present OR x != 5 OR x = 5`, "always true: this filter matches every document")
	assertErrorContains(t, `x not within 1 hours OR x within 1 hours`, "always true: this filter matches every document")
	// a missing x has no a either
	assertErrorContains(t, `x present OR x.a not present`, "always true: this filter matches every document")
	assertErrorContains(t, `o[].p not present OR o[].p present`, "always true: this filter matches every document")
	assertErrorContains(t, `a = 1 AND (x present OR x not present)`, `always true: "(x present OR x not present)" matches every document`)
}

func TestValidFilterAlmostAlwaysTrue(t *testing.T) {
	t.Parallel()

	// a missing x fails both
	mustParse(t, `x = 1 OR x != 1`)
	// o = [{}, {"p": 1}] fails both
	mustParse(t, `o[0].p present OR o[].p not present`)
	// x = null fails every one
	mustParse(t, `x not present OR x = true OR x = false OR x > 0 OR x <= 0 OR x starts "" OR x includes 1 OR x not includes 1 OR x.q present`)
}
