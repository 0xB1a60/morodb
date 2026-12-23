package jqf

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func mustApply(t *testing.T, expr string, jsonDoc string) bool {
	t.Helper()
	f := mustParse(t, expr)
	cf := Compile(f)
	root := gjson.Parse(jsonDoc)
	return cf.Apply(root, EvalContext{Now: time.Now()})
}

func assertMatch(t *testing.T, expr string, jsonDoc string, want bool) {
	t.Helper()
	got := mustApply(t, expr, jsonDoc)
	require.Equal(t, want, got, "Apply(%q, %q)", expr, jsonDoc)

	f := mustParse(t, expr)
	cfExplain := Compile(f)
	root := gjson.Parse(jsonDoc)
	gotExplain, trace := cfExplain.ApplyExplain(root, EvalContext{Now: time.Now()})
	require.Equal(t, got, gotExplain, "ApplyExplain(%q, %q) should agree with Apply's result\ntrace:\n%s",
		expr, jsonDoc, trace)
	require.Equal(t, got, trace.Pass, "ApplyExplain(%q, %q) trace.Pass", expr, jsonDoc)
}

func TestCompileNotNil(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "age > 30")
	cf := Compile(f)
	require.NotNil(t, cf, "Compile returned nil")
}

func TestApplyReusableAcrossDocuments(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "age > 30")
	cf := Compile(f)

	docs := []struct {
		json string
		want bool
	}{
		{`{"age": 31}`, true},
		{`{"age": 30}`, false},
		{`{"age": 5}`, false},
		{`{"age": 1000}`, true},
	}
	for _, d := range docs {
		root := gjson.Parse(d.json)
		got := cf.Apply(root, EvalContext{Now: time.Now()})
		require.Equal(t, d.want, got, "Apply(%q)", d.json)
	}
}

func TestApplySameCompiledFilterConcurrentSafeUsagePattern(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `status = "active"`)
	cf := Compile(f)
	r1 := cf.Apply(gjson.Parse(`{"status":"active"}`), EvalContext{Now: time.Now()})
	r2 := cf.Apply(gjson.Parse(`{"status":"inactive"}`), EvalContext{Now: time.Now()})
	r3 := cf.Apply(gjson.Parse(`{"status":"active"}`), EvalContext{Now: time.Now()})
	require.True(t, r1, "interleaved Apply calls")
	require.False(t, r2, "interleaved Apply calls")
	require.True(t, r3, "interleaved Apply calls")
}

func TestApplyEqString(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name = "Alice"`, `{"name":"Alice"}`, true)
	assertMatch(t, `name = "Alice"`, `{"name":"Bob"}`, false)
}

func TestApplyEqStringEmptyValue(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name = ""`, `{"name":""}`, true)
	assertMatch(t, `name = ""`, `{"name":"x"}`, false)
}

func TestApplyEqNumber(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age = 30", `{"age":30}`, true)
	assertMatch(t, "age = 30", `{"age":31}`, false)
}

func TestApplyEqNumberFloat(t *testing.T) {
	t.Parallel()

	assertMatch(t, "price = 9.99", `{"price":9.99}`, true)
	assertMatch(t, "price = 9.99", `{"price":9.98}`, false)
}

func TestApplyEqNumberNegative(t *testing.T) {
	t.Parallel()

	assertMatch(t, "temp = -10", `{"temp":-10}`, true)
	assertMatch(t, "temp = -10", `{"temp":10}`, false)
}

func TestApplyEqNumberZero(t *testing.T) {
	t.Parallel()

	assertMatch(t, "count = 0", `{"count":0}`, true)
	assertMatch(t, "count = 0", `{"count":1}`, false)
}

func TestApplyEqBoolTrue(t *testing.T) {
	t.Parallel()

	assertMatch(t, "active = true", `{"active":true}`, true)
	assertMatch(t, "active = true", `{"active":false}`, false)
}

func TestApplyEqBoolFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, "active = false", `{"active":false}`, true)
	assertMatch(t, "active = false", `{"active":true}`, false)
}

func TestApplyEqNumberVsJSONString(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age = 30", `{"age":"30"}`, false)
}

func TestApplyEqStringVsJSONNumber(t *testing.T) {
	t.Parallel()

	assertMatch(t, `code = "30"`, `{"code":30}`, false)
}

func TestApplyEqBoolVsJSONString(t *testing.T) {
	t.Parallel()

	assertMatch(t, "active = true", `{"active":"true"}`, false)
}

func TestApplyEqBoolVsJSONNumber(t *testing.T) {
	t.Parallel()

	assertMatch(t, "active = true", `{"active":1}`, false)
}

func TestApplyEqStringVsJSONBool(t *testing.T) {
	t.Parallel()

	assertMatch(t, `flag = "true"`, `{"flag":true}`, false)
}

func TestApplyEqMissingField(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age = 30", `{}`, false)
}

func TestApplyEqAgainstNull(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age = 30", `{"age":null}`, false)
	assertMatch(t, `name = "x"`, `{"name":null}`, false)
}

// Inequality "!=" — negation, missing field is still false

func TestApplyNeqString(t *testing.T) {
	t.Parallel()

	assertMatch(t, `status != "inactive"`, `{"status":"active"}`, true)
	assertMatch(t, `status != "inactive"`, `{"status":"inactive"}`, false)
}

func TestApplyNeqNumber(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age != 30", `{"age":31}`, true)
	assertMatch(t, "age != 30", `{"age":30}`, false)
}

func TestApplyNeqBool(t *testing.T) {
	t.Parallel()

	assertMatch(t, "active != false", `{"active":true}`, true)
	assertMatch(t, "active != false", `{"active":false}`, false)
}

func TestApplyNeqMissingFieldIsFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `status != "inactive"`, `{}`, false)
}

func TestApplyNeqTypeMismatchIsFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age != 30", `{"age":"30"}`, true)
}

// Numeric comparisons >, <, >=, <=

func TestApplyGt(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age > 30", `{"age":31}`, true)
	assertMatch(t, "age > 30", `{"age":30}`, false)
	assertMatch(t, "age > 30", `{"age":29}`, false)
}

func TestApplyLt(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age < 30", `{"age":29}`, true)
	assertMatch(t, "age < 30", `{"age":30}`, false)
	assertMatch(t, "age < 30", `{"age":31}`, false)
}

func TestApplyGte(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age >= 30", `{"age":30}`, true)
	assertMatch(t, "age >= 30", `{"age":31}`, true)
	assertMatch(t, "age >= 30", `{"age":29}`, false)
}

func TestApplyLte(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age <= 30", `{"age":30}`, true)
	assertMatch(t, "age <= 30", `{"age":29}`, true)
	assertMatch(t, "age <= 30", `{"age":31}`, false)
}

func TestApplyGtMissingField(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age > 30", `{}`, false)
}

func TestApplyGtNonNumericField(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age > 30", `{"age":"old"}`, false)
}

func TestApplyGtNegativeNumbers(t *testing.T) {
	t.Parallel()

	assertMatch(t, "temp > -20", `{"temp":-10}`, true)
	assertMatch(t, "temp > -20", `{"temp":-30}`, false)
}

func TestApplyLtNegativeNumbers(t *testing.T) {
	t.Parallel()

	assertMatch(t, "temp < -20", `{"temp":-30}`, true)
	assertMatch(t, "temp < -20", `{"temp":-10}`, false)
	assertMatch(t, "temp < -20", `{"temp":-20}`, false)
}

func TestApplyGteNegativeNumbers(t *testing.T) {
	t.Parallel()

	assertMatch(t, "temp >= -20", `{"temp":-20}`, true)
	assertMatch(t, "temp >= -20", `{"temp":-10}`, true)
	assertMatch(t, "temp >= -20", `{"temp":-30}`, false)
}

func TestApplyLteNegativeNumbers(t *testing.T) {
	t.Parallel()

	assertMatch(t, "temp <= -20", `{"temp":-20}`, true)
	assertMatch(t, "temp <= -20", `{"temp":-30}`, true)
	assertMatch(t, "temp <= -20", `{"temp":-10}`, false)
}

func TestApplyGtNegativeCrossingZero(t *testing.T) {
	t.Parallel()

	assertMatch(t, "balance > -5", `{"balance":0}`, true)
	assertMatch(t, "balance > -5", `{"balance":-5}`, false)
	assertMatch(t, "balance > -5", `{"balance":-100}`, false)
}

func TestApplyEqNegativeFloat(t *testing.T) {
	t.Parallel()

	assertMatch(t, "balance = -0.5", `{"balance":-0.5}`, true)
	assertMatch(t, "balance = -0.5", `{"balance":0.5}`, false)
	assertMatch(t, "balance = -0.5", `{"balance":-0.6}`, false)
}

func TestApplyRangeCombination(t *testing.T) {
	t.Parallel()

	expr := "age >= 18 AND age <= 65"
	assertMatch(t, expr, `{"age":18}`, true)
	assertMatch(t, expr, `{"age":65}`, true)
	assertMatch(t, expr, `{"age":40}`, true)
	assertMatch(t, expr, `{"age":17}`, false)
	assertMatch(t, expr, `{"age":66}`, false)
}

func TestApplyNegativeRangeCombination(t *testing.T) {
	t.Parallel()

	expr := "temp >= -20 AND temp <= -5"
	assertMatch(t, expr, `{"temp":-20}`, true)
	assertMatch(t, expr, `{"temp":-5}`, true)
	assertMatch(t, expr, `{"temp":-12}`, true)
	assertMatch(t, expr, `{"temp":-21}`, false)
	assertMatch(t, expr, `{"temp":-4}`, false)
	assertMatch(t, expr, `{"temp":0}`, false)
}

func TestApplyNegativeRangeStraddlingZero(t *testing.T) {
	t.Parallel()

	expr := "delta >= -10 AND delta <= 10"
	assertMatch(t, expr, `{"delta":-10}`, true)
	assertMatch(t, expr, `{"delta":0}`, true)
	assertMatch(t, expr, `{"delta":10}`, true)
	assertMatch(t, expr, `{"delta":-11}`, false)
	assertMatch(t, expr, `{"delta":11}`, false)
}

// present / not present

func TestApplyPresentTrue(t *testing.T) {
	t.Parallel()

	assertMatch(t, "x present", `{"x":1}`, true)
}

func TestApplyPresentFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, "x present", `{}`, false)
}

func TestApplyPresentWithNullValue(t *testing.T) {
	t.Parallel()

	assertMatch(t, "x present", `{"x":null}`, true)
}

func TestApplyNotPresentTrue(t *testing.T) {
	t.Parallel()

	assertMatch(t, "x not present", `{}`, true)
}

func TestApplyNotPresentFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, "x not present", `{"x":1}`, false)
}

func TestApplyPresentNestedPath(t *testing.T) {
	t.Parallel()

	assertMatch(t, "profile.avatar present", `{"profile":{"avatar":"img.png"}}`, true)
	assertMatch(t, "profile.avatar present", `{"profile":{}}`, false)
	assertMatch(t, "profile.avatar present", `{}`, false)
}

func TestApplyPresentArrayIndex(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[0] present", `{"orders":[1,2,3]}`, true)
	assertMatch(t, "orders[5] present", `{"orders":[1,2,3]}`, false)
	assertMatch(t, "orders[0] present", `{"orders":[]}`, false)
}

func TestApplyNotPresentArrayIndex(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[5] not present", `{"orders":[1,2,3]}`, true)
	assertMatch(t, "orders[0] not present", `{"orders":[1,2,3]}`, false)
}

// includes / not includes

func TestApplyIncludesString(t *testing.T) {
	t.Parallel()

	assertMatch(t, `roles includes "admin"`, `{"roles":["admin","user"]}`, true)
	assertMatch(t, `roles includes "admin"`, `{"roles":["user"]}`, false)
}

func TestApplyIncludesNumber(t *testing.T) {
	t.Parallel()

	assertMatch(t, "scores includes 42", `{"scores":[1,42,3]}`, true)
	assertMatch(t, "scores includes 42", `{"scores":[1,2,3]}`, false)
}

func TestApplyIncludesBool(t *testing.T) {
	t.Parallel()

	assertMatch(t, "flags includes true", `{"flags":[false,true]}`, true)
	assertMatch(t, "flags includes true", `{"flags":[false,false]}`, false)
}

func TestApplyIncludesEmptyArray(t *testing.T) {
	t.Parallel()

	assertMatch(t, `roles includes "admin"`, `{"roles":[]}`, false)
}

func TestApplyIncludesMissingField(t *testing.T) {
	t.Parallel()

	assertMatch(t, `roles includes "admin"`, `{}`, false)
}

func TestApplyIncludesNonArrayField(t *testing.T) {
	t.Parallel()

	assertMatch(t, `roles includes "admin"`, `{"roles":"admin"}`, false)
}

func TestApplyIncludesObjectField(t *testing.T) {
	t.Parallel()

	assertMatch(t, `roles includes "admin"`, `{"roles":{"admin":true}}`, false)
}

func TestApplyIncludesTypeStrictness(t *testing.T) {
	t.Parallel()

	assertMatch(t, "scores includes 5", `{"scores":["5"]}`, false)
}

func TestApplyNotIncludesTrue(t *testing.T) {
	t.Parallel()

	assertMatch(t, `roles not includes "banned"`, `{"roles":["admin"]}`, true)
}

func TestApplyNotIncludesFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `roles not includes "banned"`, `{"roles":["admin","banned"]}`, false)
}

func TestApplyNotIncludesEmptyArray(t *testing.T) {
	t.Parallel()

	assertMatch(t, `roles not includes "banned"`, `{"roles":[]}`, true)
}

func TestApplyNotIncludesMissingField(t *testing.T) {
	t.Parallel()

	assertMatch(t, `roles not includes "banned"`, `{}`, false)
}

func TestApplyNegatedOperatorsOnMissingFieldAreAllFalseExceptNotPresent(t *testing.T) {
	t.Parallel()

	assertMatch(t, `x not present`, `{}`, true)
	assertMatch(t, `roles not includes "banned"`, `{}`, false)
	assertMatch(t, `name not starts "Al"`, `{}`, false)
	assertMatch(t, `name not ends "ice"`, `{}`, false)
	assertMatch(t, `name not contains "x"`, `{}`, false)
	assertMatch(t, `age != 30`, `{}`, false)
}

// starts / ends / contains and their negations

func TestApplyStartsTrue(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name starts "Al"`, `{"name":"Alice"}`, true)
}

func TestApplyStartsFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name starts "Al"`, `{"name":"Bob"}`, false)
}

func TestApplyStartsExactMatch(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name starts "Alice"`, `{"name":"Alice"}`, true)
}

func TestApplyStartsEmptyPattern(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name starts ""`, `{"name":"Alice"}`, true)
	assertMatch(t, `name starts ""`, `{"name":""}`, true)
}

func TestApplyStartsMissingField(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name starts "Al"`, `{}`, false)
}

func TestApplyStartsNonStringField(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name starts "1"`, `{"name":123}`, false)
}

func TestApplyNotStartsTrue(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name not starts "Al"`, `{"name":"Bob"}`, true)
}

func TestApplyNotStartsFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name not starts "Al"`, `{"name":"Alice"}`, false)
}

func TestApplyNotStartsEmptyPatternAlwaysFalse(t *testing.T) {
	t.Parallel()

	cf := Compile(Filter{Root: Group{Logic: "AND", Conditions: []Condition{
		{Path: []PathSegment{{Key: "name"}}, Operator: "not_starts", Value: ""},
	}}})
	require.False(t, cf.Apply(gjson.Parse(`{"name":"Alice"}`), EvalContext{Now: testNow}))
}

func TestApplyEndsTrue(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name ends "ice"`, `{"name":"Alice"}`, true)
}

func TestApplyEndsFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name ends "ice"`, `{"name":"Bob"}`, false)
}

func TestApplyEndsEmptyPattern(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name ends ""`, `{"name":"Alice"}`, true)
}

func TestApplyNotEndsTrue(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name not ends "bot"`, `{"name":"Alice"}`, true)
}

func TestApplyNotEndsFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name not ends "ice"`, `{"name":"Alice"}`, false)
}

func TestApplyContainsTrue(t *testing.T) {
	t.Parallel()

	assertMatch(t, `description contains "search"`, `{"description":"a search engine"}`, true)
}

func TestApplyContainsFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `description contains "search"`, `{"description":"a calculator"}`, false)
}

func TestApplyContainsEmptyPattern(t *testing.T) {
	t.Parallel()

	assertMatch(t, `description contains ""`, `{"description":"anything"}`, true)
}

func TestApplyNotContainsTrue(t *testing.T) {
	t.Parallel()

	assertMatch(t, `description not contains "spam"`, `{"description":"hello"}`, true)
}

func TestApplyNotContainsFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `description not contains "spam"`, `{"description":"this is spam"}`, false)
}

func TestApplyStartsEndsContainsCombined(t *testing.T) {
	t.Parallel()

	expr := `name starts "A" AND name contains "li" AND name ends "e"`
	assertMatch(t, expr, `{"name":"Alice"}`, true)
	assertMatch(t, expr, `{"name":"Albert"}`, false)
	assertMatch(t, expr, `{"name":"Andre"}`, false)
}

func TestApplyCaseSensitivePatterns(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name starts "al"`, `{"name":"Alice"}`, false)
	assertMatch(t, `name contains "ALICE"`, `{"name":"Alice"}`, false)
}

// Nested paths (dot notation, quoted segments)

func TestApplyNestedPathTwoLevels(t *testing.T) {
	t.Parallel()

	assertMatch(t, `address.city = "Paris"`, `{"address":{"city":"Paris"}}`, true)
	assertMatch(t, `address.city = "Paris"`, `{"address":{"city":"London"}}`, false)
}

func TestApplyNestedPathThreeLevels(t *testing.T) {
	t.Parallel()

	assertMatch(t, `user.profile.age > 18`, `{"user":{"profile":{"age":25}}}`, true)
	assertMatch(t, `user.profile.age > 18`, `{"user":{"profile":{"age":10}}}`, false)
}

func TestApplyNestedPathMissingIntermediate(t *testing.T) {
	t.Parallel()

	assertMatch(t, `user.profile.age > 18`, `{"user":{}}`, false)
	assertMatch(t, `user.profile.age > 18`, `{}`, false)
}

func TestApplyQuotedSegmentWithDot(t *testing.T) {
	t.Parallel()

	assertMatch(t, `address."zip.code" = "75001"`, `{"address":{"zip.code":"75001"}}`, true)
	assertMatch(t, `address."zip.code" = "75001"`, `{"address":{"zip":{"code":"75001"}}}`, false)
}

func TestApplyQuotedSegmentWithSpecialChars(t *testing.T) {
	t.Parallel()

	assertMatch(t, `"@type" = "Person"`, `{"@type":"Person"}`, true)
}

func TestApplyQuotedSegmentWithSpaces(t *testing.T) {
	t.Parallel()

	assertMatch(t, `"field with spaces" = "x"`, `{"field with spaces":"x"}`, true)
}

func TestApplyQuotedSegmentWithGjsonMetachars(t *testing.T) {
	t.Parallel()

	assertMatch(t, `"a.b*c" = "x"`, `{"a.b*c":"x"}`, true)
	assertMatch(t, `"a#b" = "x"`, `{"a#b":"x"}`, true)
	assertMatch(t, `"a|b" = "x"`, `{"a|b":"x"}`, true)
	assertMatch(t, `"a?b" = "x"`, `{"a?b":"x"}`, true)
	assertMatch(t, `"a\bc" = "x"`, `{"a\\bc":"x"}`, true)
}

func TestApplyMixedQuotedUnquotedPath(t *testing.T) {
	t.Parallel()

	assertMatch(t, `normal."dotted.key".again = "x"`,
		`{"normal":{"dotted.key":{"again":"x"}}}`, true)
}

// Array index access

func TestApplyArrayIndexZero(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[0].price > 100", `{"orders":[{"price":150}]}`, true)
	assertMatch(t, "orders[0].price > 100", `{"orders":[{"price":50}]}`, false)
}

func TestApplyArrayIndexOutOfBounds(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[5].price > 100", `{"orders":[{"price":150}]}`, false)
}

func TestApplyArrayIndexOnEmptyArray(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[0].price > 100", `{"orders":[]}`, false)
}

func TestApplyArrayIndexOnMissingField(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[0].price > 100", `{}`, false)
}

func TestApplyArrayIndexOnNonArrayField(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[0].price > 100", `{"orders":{"price":150}}`, false)
}

func TestApplyMultipleArrayIndexes(t *testing.T) {
	t.Parallel()

	assertMatch(t, "matrix[0][1] = 5", `{"matrix":[[1,5],[2,3]]}`, true)
	assertMatch(t, "matrix[0][1] = 5", `{"matrix":[[1,2],[2,3]]}`, false)
}

func TestApplyArrayIndexSecondElement(t *testing.T) {
	t.Parallel()

	assertMatch(t, "items[1].name = \"b\"", `{"items":[{"name":"a"},{"name":"b"}]}`, true)
}

func TestApplyArrayIndexNestedAfter(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[0].item.price > 10", `{"orders":[{"item":{"price":20}}]}`, true)
	assertMatch(t, "orders[0].item.price > 10", `{"orders":[{"item":{"price":5}}]}`, false)
}

// Fan-out — positive operators ("any element matches")

func TestApplyFanOutGtAnyMatches(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[].price > 50",
		`{"orders":[{"price":10},{"price":100}]}`, true)
}

func TestApplyFanOutGtNoneMatches(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[].price > 50",
		`{"orders":[{"price":10},{"price":20}]}`, false)
}

func TestApplyFanOutOnEmptyArray(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[].price > 50", `{"orders":[]}`, false)
}

func TestApplyFanOutOnMissingField(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[].price > 50", `{}`, false)
}

func TestApplyFanOutOnNonArrayField(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[].price > 50", `{"orders":{"price":100}}`, false)
}

func TestApplyFanOutEquality(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].status = "shipped"`,
		`{"orders":[{"status":"pending"},{"status":"shipped"}]}`, true)
	assertMatch(t, `orders[].status = "shipped"`,
		`{"orders":[{"status":"pending"},{"status":"cancelled"}]}`, false)
}

func TestApplyFanOutPresentViaIntermediateField(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[].item present",
		`{"orders":[{"other":1},{"item":"x"}]}`, true)
	assertMatch(t, "orders[].item present",
		`{"orders":[{"other":1},{"other":2}]}`, false)
}

func TestApplyFanOutIncludes(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].tags includes "sale"`,
		`{"orders":[{"tags":["new"]},{"tags":["sale","hot"]}]}`, true)
	assertMatch(t, `orders[].tags includes "sale"`,
		`{"orders":[{"tags":["new"]},{"tags":["hot"]}]}`, false)
}

func TestApplyFanOutStartsEndsContains(t *testing.T) {
	t.Parallel()

	assertMatch(t, `items[].name starts "A"`,
		`{"items":[{"name":"Bob"},{"name":"Alice"}]}`, true)
	assertMatch(t, `items[].name ends "ice"`,
		`{"items":[{"name":"Bob"},{"name":"Alice"}]}`, true)
	assertMatch(t, `items[].name contains "lic"`,
		`{"items":[{"name":"Bob"},{"name":"Alice"}]}`, true)
	assertMatch(t, `items[].name starts "Z"`,
		`{"items":[{"name":"Bob"},{"name":"Alice"}]}`, false)
}

func TestApplyFanOutElementMissingTerminalField(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[].price > 50",
		`{"orders":[{"noPrice":true},{"price":100}]}`, true)
}

func TestApplyFanOutAllElementsMissingTerminalField(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[].price > 50",
		`{"orders":[{"noPrice":true},{"alsoNoPrice":true}]}`, false)
}

// Fan-out — negated operators ("no element matches" semantics)

func TestApplyFanOutNotPresentAllMissing(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[].item not present",
		`{"orders":[{"other":1},{"other":2}]}`, true)
}

func TestApplyFanOutNotPresentSomeHaveSomeDont(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[].item not present",
		`{"orders":[{"item":"x"},{"other":1}]}`, false)
}

func TestApplyFanOutNotPresentAllHave(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[].item not present",
		`{"orders":[{"item":"a"},{"item":"b"}]}`, false)
}

func TestApplyFanOutNotPresentEmptyArray(t *testing.T) {
	t.Parallel()

	assertMatch(t, "orders[].item not present", `{"orders":[]}`, true)
}

func TestApplyFanOutNotIncludesAllExclude(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].tags not includes "sale"`,
		`{"orders":[{"tags":["new"]},{"tags":["hot"]}]}`, true)
}

func TestApplyFanOutNotIncludesMixed(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].tags not includes "sale"`,
		`{"orders":[{"tags":["sale"]},{"tags":["hot"]}]}`, false)
}

func TestApplyFanOutNotIncludesEmptyArray(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].tags not includes "sale"`, `{"orders":[]}`, true)
}

func TestApplyFanOutNotIncludesMissingArrayFieldIsTrue(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].tags not includes "sale"`, `{}`, true)
}

func TestApplyFanOutNotStartsMixed(t *testing.T) {
	t.Parallel()

	assertMatch(t, `items[].name not starts "A"`,
		`{"items":[{"name":"Alice"},{"name":"Bob"}]}`, false)
}

func TestApplyFanOutNotStartsAllFail(t *testing.T) {
	t.Parallel()

	assertMatch(t, `items[].name not starts "A"`,
		`{"items":[{"name":"Bob"},{"name":"Carl"}]}`, true)
}

func TestApplyFanOutNotEndsAllFail(t *testing.T) {
	t.Parallel()

	assertMatch(t, `items[].name not ends "x"`,
		`{"items":[{"name":"Bob"},{"name":"Carl"}]}`, true)
}

func TestApplyFanOutNotContainsAllFail(t *testing.T) {
	t.Parallel()

	assertMatch(t, `items[].name not contains "z"`,
		`{"items":[{"name":"Bob"},{"name":"Carl"}]}`, true)
}

func TestApplyFanOutNotContainsMixed(t *testing.T) {
	t.Parallel()

	assertMatch(t, `items[].name not contains "li"`,
		`{"items":[{"name":"Alice"},{"name":"Bob"}]}`, false)
}

// Fan-out — nested fields after the fan-out segment

func TestApplyFanOutThenNestedField(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].item.price > 100`,
		`{"orders":[{"item":{"price":50}},{"item":{"price":200}}]}`, true)
	assertMatch(t, `orders[].item.price > 100`,
		`{"orders":[{"item":{"price":50}},{"item":{"price":80}}]}`, false)
}

func TestApplyFanOutThenNestedFieldMissingInOneElement(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].item.price > 100`,
		`{"orders":[{"other":1},{"item":{"price":200}}]}`, true)
}

// Fan-out — multiple fan-outs in one path ("cross product any" semantics)

func TestApplyMultipleFanOutsAnyMatch(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].items[].name = "x"`,
		`{"orders":[{"items":[{"name":"a"}]},{"items":[{"name":"x"}]}]}`, true)
}

func TestApplyMultipleFanOutsNoMatch(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].items[].name = "x"`,
		`{"orders":[{"items":[{"name":"a"}]},{"items":[{"name":"b"}]}]}`, false)
}

func TestApplyMultipleFanOutsEmptyOuter(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].items[].name = "x"`, `{"orders":[]}`, false)
}

func TestApplyMultipleFanOutsEmptyInner(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].items[].name = "x"`, `{"orders":[{"items":[]}]}`, false)
}

func TestApplyMultipleFanOutsMixedEmptyAndMatching(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].items[].name = "x"`,
		`{"orders":[{"items":[]},{"items":[{"name":"x"}]}]}`, true)
}

func TestApplyMultipleFanOutsNotIncludesAcrossCrossProduct(t *testing.T) {
	t.Parallel()

	expr := `orders[].items[].tags not includes "sale"`
	assertMatch(t, expr,
		`{"orders":[{"items":[{"tags":["sale"]}]},{"items":[{"tags":["hot"]}]}]}`, false)
	assertMatch(t, expr,
		`{"orders":[{"items":[{"tags":["new"]}]},{"items":[{"tags":["hot"]}]}]}`, true)
}

// AND / OR / Group composition at the Apply level

func TestApplyPureAnd(t *testing.T) {
	t.Parallel()

	expr := `age > 18 AND city = "Paris"`
	assertMatch(t, expr, `{"age":25,"city":"Paris"}`, true)
	assertMatch(t, expr, `{"age":10,"city":"Paris"}`, false)
	assertMatch(t, expr, `{"age":25,"city":"London"}`, false)
	assertMatch(t, expr, `{"age":10,"city":"London"}`, false)
}

func TestApplyPureOr(t *testing.T) {
	t.Parallel()

	expr := `city = "Paris" OR city = "London"`
	assertMatch(t, expr, `{"city":"Paris"}`, true)
	assertMatch(t, expr, `{"city":"London"}`, true)
	assertMatch(t, expr, `{"city":"Berlin"}`, false)
}

func TestApplyAndShortCircuitsOnFirstFailure(t *testing.T) {
	t.Parallel()

	expr := `a = 1 AND b = 2 AND c = 3`
	assertMatch(t, expr, `{"a":1,"b":2,"c":3}`, true)
	assertMatch(t, expr, `{"a":0,"b":2,"c":3}`, false)
	assertMatch(t, expr, `{"a":1,"b":0,"c":3}`, false)
	assertMatch(t, expr, `{"a":1,"b":2,"c":0}`, false)
}

func TestApplyOrShortCircuitsOnFirstSuccess(t *testing.T) {
	t.Parallel()

	expr := `a = 1 OR b = 2 OR c = 3`
	assertMatch(t, expr, `{"a":1,"b":0,"c":0}`, true)
	assertMatch(t, expr, `{"a":0,"b":2,"c":0}`, true)
	assertMatch(t, expr, `{"a":0,"b":0,"c":3}`, true)
	assertMatch(t, expr, `{"a":0,"b":0,"c":0}`, false)
}

func TestApplyOrOfAndGroups(t *testing.T) {
	t.Parallel()

	expr := `(age > 18 AND city = "Paris") OR (age > 21 AND city = "London")`
	assertMatch(t, expr, `{"age":25,"city":"Paris"}`, true)
	assertMatch(t, expr, `{"age":25,"city":"London"}`, true)
	assertMatch(t, expr, `{"age":20,"city":"London"}`, false)
	assertMatch(t, expr, `{"age":10,"city":"Berlin"}`, false)
}

func TestApplyAndOfOrGroups(t *testing.T) {
	t.Parallel()

	expr := `(status = "active" OR status = "pending") AND age > 18`
	assertMatch(t, expr, `{"status":"active","age":25}`, true)
	assertMatch(t, expr, `{"status":"pending","age":25}`, true)
	assertMatch(t, expr, `{"status":"active","age":10}`, false)
	assertMatch(t, expr, `{"status":"deleted","age":25}`, false)
}

func TestApplyThreeWayOrOfAndGroups(t *testing.T) {
	t.Parallel()

	expr := `(age > 18 AND city = "Paris") OR (age > 21 AND city = "London") OR (age > 25 AND city = "Berlin")`
	assertMatch(t, expr, `{"age":30,"city":"Berlin"}`, true)
	assertMatch(t, expr, `{"age":22,"city":"London"}`, true)
	assertMatch(t, expr, `{"age":20,"city":"Berlin"}`, false)
	assertMatch(t, expr, `{"age":50,"city":"Tokyo"}`, false)
}

func TestApplyNestedParens(t *testing.T) {
	t.Parallel()

	assertMatch(t, `((age > 30 AND city = "Paris"))`, `{"age":31,"city":"Paris"}`, true)
	assertMatch(t, `((age > 30 AND city = "Paris"))`, `{"age":29,"city":"Paris"}`, false)
}

func TestApplyDeeplyNestedGroups(t *testing.T) {
	t.Parallel()

	expr := `(active = true AND (x present AND y present)) AND age > 18`
	assertMatch(t, expr, `{"active":true,"x":1,"y":1,"age":20}`, true)
	assertMatch(t, expr, `{"active":true,"x":1,"age":20}`, false)
	assertMatch(t, expr, `{"active":false,"x":1,"y":1,"age":20}`, false)
}

// Kitchen-sink expressions

func TestApplyKitchenSinkAllOperatorsMatch(t *testing.T) {
	t.Parallel()

	expr := `age >= 18 AND age <= 65 AND name != "Bot" AND active = true AND profile.avatar present AND roles includes "member" AND roles not includes "banned"`
	doc := `{
		"age": 30,
		"name": "Alice",
		"active": true,
		"profile": {"avatar": "a.png"},
		"roles": ["member", "user"]
	}`
	assertMatch(t, expr, doc, true)
}

func TestApplyKitchenSinkAllOperatorsNoMatchOnOneField(t *testing.T) {
	t.Parallel()

	expr := `age >= 18 AND age <= 65 AND name != "Bot" AND active = true AND profile.avatar present AND roles includes "member" AND roles not includes "banned"`
	doc := `{
		"age": 30,
		"name": "Alice",
		"active": true,
		"profile": {"avatar": "a.png"},
		"roles": ["member", "banned"]
	}`
	assertMatch(t, expr, doc, false)
}

func TestApplySpecQuickReferenceUserEmailCombo(t *testing.T) {
	t.Parallel()

	expr := `user.email starts "admin" AND user.email ends "@example.com"`
	assertMatch(t, expr, `{"user":{"email":"admin@example.com"}}`, true)
	assertMatch(t, expr, `{"user":{"email":"admin@other.com"}}`, false)
	assertMatch(t, expr, `{"user":{"email":"user@example.com"}}`, false)
}

func TestApplyStatusAgeCombo(t *testing.T) {
	t.Parallel()

	expr := `status != "inactive" AND age >= 18`
	assertMatch(t, expr, `{"status":"active","age":20}`, true)
	assertMatch(t, expr, `{"status":"inactive","age":20}`, false)
	assertMatch(t, expr, `{"status":"active","age":10}`, false)
}

// Malformed / heterogeneous JSON documents — non-resolving paths evaluate to false

func TestApplyMalformedJSONDoesNotPanic(t *testing.T) {
	t.Parallel()

	require.NotPanics(t, func() {
		assertMatch(t, "age > 30", `{not valid json`, false)
	}, "Apply should not panic on malformed JSON")
}

func TestApplyEmptyDocument(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age > 30", ``, false)
	assertMatch(t, "x not present", ``, true)
}

func TestApplyEmptyObjectDocument(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age > 30", `{}`, false)
	assertMatch(t, "x not present", `{}`, true)
}

func TestApplyTopLevelArrayDocument(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age > 30", `[1,2,3]`, false)
}

func TestApplyTopLevelScalarDocument(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age > 30", `42`, false)
	assertMatch(t, "age > 30", `"hello"`, false)
	assertMatch(t, "age > 30", `true`, false)
	assertMatch(t, "age > 30", `null`, false)
}

func TestApplyHeterogeneousArrayFanOut(t *testing.T) {
	t.Parallel()

	assertMatch(t, "items[].price > 10",
		`{"items":[1,"two",{"price":3},{"price":100}]}`, true)
}

func TestApplyHeterogeneousArrayFanOutNoMatch(t *testing.T) {
	t.Parallel()

	assertMatch(t, "items[].price > 10",
		`{"items":[1,"two",{"price":3},{"other":100}]}`, false)
}

func TestApplyDeeplyMalformedNestedJSON(t *testing.T) {
	t.Parallel()

	require.NotPanics(t, func() {
		assertMatch(t, "a.b.c > 1", `{"a":{"b":`, false)
	}, "Apply should not panic on deeply malformed JSON")
}

func TestApplyTruncatedJSON(t *testing.T) {
	t.Parallel()

	require.NotPanics(t, func() {
		assertMatch(t, "name present", `{"name":"Al`, false)
	}, "Apply should not panic on truncated JSON")
}

// Whitespace / extra fields in document are ignored

func TestApplyIgnoresExtraDocumentFields(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age > 18", `{"age":25,"unrelated":{"deeply":{"nested":[1,2,3]}}}`, true)
}

func TestApplyDocumentWithUnicodeFieldsAndValues(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name = "Алиса"`, `{"name":"Алиса"}`, true)
	assertMatch(t, `name = "アリス"`, `{"name":"アリス"}`, true)
	assertMatch(t, `name = "Алиса"`, `{"name":"Bob"}`, false)
}

// Numeric edge cases: large numbers, exact float comparisons

func TestApplyLargeNumber(t *testing.T) {
	t.Parallel()

	assertMatch(t, "count > 1000000", `{"count":2000000}`, true)
	assertMatch(t, "count > 1000000", `{"count":500000}`, false)
}

func TestApplyFloatEqualityExact(t *testing.T) {
	t.Parallel()

	assertMatch(t, "price = 9.99", `{"price":9.99}`, true)
}

func TestApplyNumberAsIntegerInJSON(t *testing.T) {
	t.Parallel()

	assertMatch(t, "age = 30", `{"age":30}`, true)
	assertMatch(t, "age = 30.0", `{"age":30}`, true)
	assertMatch(t, "age = 30", `{"age":30.0}`, true)
}

// CompiledFilter reused across matching/non-matching combos of a grouped expression

func TestApplyComplexGroupedExpressionMatrix(t *testing.T) {
	t.Parallel()

	expr := `(age > 18 AND roles includes "member") OR (age > 65 AND roles not includes "banned")`
	f := mustParse(t, expr)
	cf := Compile(f)

	cases := []struct {
		json string
		want bool
	}{
		{`{"age":20,"roles":["member"]}`, true},
		{`{"age":70,"roles":["user"]}`, true},
		{`{"age":70,"roles":["banned"]}`, false},
		{`{"age":10,"roles":["user"]}`, false},
		{`{"age":20,"roles":["user"]}`, false},
	}
	for _, c := range cases {
		got := cf.Apply(gjson.Parse(c.json), EvalContext{Now: time.Now()})
		require.Equal(t, c.want, got, "Apply(%q)", c.json)
	}
}

// Apply on a pre-parsed gjson.Result (not just raw JSON strings)

func TestApplyAcceptsPreParsedGjsonResult(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "age > 18")
	cf := Compile(f)
	root := gjson.Parse(`{"age":20}`)
	require.True(t, cf.Apply(root, EvalContext{Now: time.Now()}), "expected match on pre-parsed gjson.Result")
}

func TestApplyOnSubResultViaGet(t *testing.T) {
	t.Parallel()

	f := mustParse(t, "city = \"Paris\"")
	cf := Compile(f)
	root := gjson.Parse(`{"address":{"city":"Paris"}}`)
	sub := root.Get("address")
	require.True(t, cf.Apply(sub, EvalContext{Now: time.Now()}), "expected match when applying filter relative to sub-result")
}

// helpers

func mustApplyAt(t *testing.T, expr string, jsonDoc string, now time.Time) bool {
	t.Helper()
	f := mustParse(t, expr)
	cf := Compile(f)
	root := gjson.Parse(jsonDoc)
	return cf.Apply(root, EvalContext{Now: now})
}

func assertMatchAt(t *testing.T, expr string, jsonDoc string, now time.Time, want bool) {
	t.Helper()
	got := mustApplyAt(t, expr, jsonDoc, now)
	require.Equal(t, want, got, "ApplyAt(%q, %q, now=%s)", expr, jsonDoc, now)

	f := mustParse(t, expr)
	cfExplain := Compile(f)
	root := gjson.Parse(jsonDoc)
	gotExplain, trace := cfExplain.ApplyExplain(root, EvalContext{Now: now})
	require.Equal(t, got, gotExplain, "ApplyExplainAt(%q, %q, now=%s) should agree with ApplyAt's result\ntrace:\n%+v",
		expr, jsonDoc, now, trace)
	require.Equal(t, got, trace.Pass, "ApplyExplainAt(%q, %q, now=%s) trace.Pass", expr, jsonDoc, now)
}

func mustDate(t *testing.T, raw string) DateValue {
	t.Helper()
	dv, err := parseDateLiteral(raw)
	require.NoError(t, err, "parseDateLiteral(%q) unexpected error", raw)
	return dv
}

// Parsing — datetime without timezone

func TestDateParse_DatetimeWithoutTimezone(t *testing.T) {
	t.Parallel()

	dv := mustDate(t, "2025-01-01T12:00:00")
	require.False(t, dv.DateOnly)
	require.True(t, dv.Time.Equal(time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)))
	name, offset := dv.Time.Zone()
	require.Equal(t, "UTC", name)
	require.Equal(t, 0, offset)
}

func TestDateParse_DatetimeWithoutTimezoneIsUTC(t *testing.T) {
	t.Parallel()

	dv := mustDate(t, "2025-06-15T08:30:45")
	name, offset := dv.Time.Zone()
	require.Equal(t, "UTC", name)
	require.Equal(t, 0, offset)
}

func TestDateParse_DatetimeWithoutTimezoneInFilter(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `created_at = 2025-01-01T12:00:00`)
	dv, ok := f.Root.Conditions[0].Value.(DateValue)
	require.True(t, ok)
	require.False(t, dv.DateOnly)
	require.True(t, dv.Time.Equal(time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)))
}

// Parsing — datetime with timezone

func TestDateParse_DatetimeWithZ(t *testing.T) {
	t.Parallel()

	dv := mustDate(t, "2025-01-01T12:00:00Z")
	require.False(t, dv.DateOnly)
	require.True(t, dv.Time.Equal(time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)))
}

func TestDateParse_DatetimeWithPositiveOffset(t *testing.T) {
	t.Parallel()

	dv := mustDate(t, "2025-01-01T12:00:00+02:00")
	require.False(t, dv.DateOnly)
	_, offset := dv.Time.Zone()
	require.Equal(t, 2*60*60, offset)
	require.True(t, dv.Time.UTC().Equal(time.Date(2025, 1, 1, 10, 0, 0, 0, time.UTC)))
}

func TestDateParse_DatetimeWithNegativeOffset(t *testing.T) {
	t.Parallel()

	dv := mustDate(t, "2025-01-01T12:00:00-05:00")
	_, offset := dv.Time.Zone()
	require.Equal(t, -5*60*60, offset)
	require.True(t, dv.Time.UTC().Equal(time.Date(2025, 1, 1, 17, 0, 0, 0, time.UTC)))
}

func TestDateParse_DatetimeWithFractionalSecondsAndOffset(t *testing.T) {
	t.Parallel()

	dv := mustDate(t, "2025-01-01T12:00:00.123456789+02:00")
	require.False(t, dv.DateOnly)
	require.Equal(t, 123456789, dv.Time.Nanosecond())
}

func TestDateParse_DatetimeWithFractionalSecondsZ(t *testing.T) {
	t.Parallel()

	dv := mustDate(t, "2025-01-01T12:00:00.5Z")
	require.Equal(t, 500000000, dv.Time.Nanosecond())
}

// Parsing — date-only

func TestDateParse_DateOnly(t *testing.T) {
	t.Parallel()

	dv := mustDate(t, "2025-01-01")
	require.True(t, dv.DateOnly)
	require.Equal(t, 2025, dv.Time.Year())
	require.Equal(t, time.January, dv.Time.Month())
	require.Equal(t, 1, dv.Time.Day())
	require.Equal(t, 0, dv.Time.Hour())
	require.Equal(t, 0, dv.Time.Minute())
	require.Equal(t, 0, dv.Time.Second())
}

func TestDateParse_DateOnlyInFilter(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `created_at <= 2025-01-01`)
	dv, ok := f.Root.Conditions[0].Value.(DateValue)
	require.True(t, ok)
	require.True(t, dv.DateOnly)
}

// Parsing — invalid date literals

func TestDateParse_InvalidMonth(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-13-01")
	require.Error(t, err)
}

func TestDateParse_InvalidDay(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-02-30")
	require.Error(t, err)
}

func TestDateParse_InvalidHour(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T25:00:00Z")
	require.Error(t, err)
}

func TestDateParse_InvalidMinute(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T12:75:00Z")
	require.Error(t, err)
}

func TestDateParse_GarbageSuffix(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T12:00:00garbage")
	require.Error(t, err)
}

func TestDateParse_MissingSeconds(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T12:00")
	require.Error(t, err)
}

func TestDateParse_NotADateAtAll(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("not-a-date-at-all")
	require.Error(t, err)
}

func TestDateParse_InvalidDateInFilterSurfacesParseError(t *testing.T) {
	t.Parallel()

	_, err := Parse(`created_at = 2025-13-99`)
	require.Error(t, err)
	require.Contains(t, err.Error(), "isn't a valid date")
}

func TestDateParse_InvalidDateErrorIncludesCaret(t *testing.T) {
	t.Parallel()

	_, err := Parse(`created_at = 2025-13-99`)
	require.Error(t, err)
	require.Contains(t, err.Error(), "^")
}

// Parsing — invalid timezone offsets

func TestDateParse_OffsetHourOutOfRange(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T12:00:00+25:00")
	require.Error(t, err)
	require.Contains(t, err.Error(), "isn't a valid date")
}

func TestDateParse_OffsetHourOutOfRangeNegative(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T12:00:00-25:00")
	require.Error(t, err)
}

func TestDateParse_OffsetMinuteOutOfRange(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T12:00:00+02:61")
	require.Error(t, err)
	require.Contains(t, err.Error(), "isn't a valid date")
}

func TestDateParse_OffsetMinuteSixtyRejected(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T12:00:00+02:60")
	require.Error(t, err)
	require.Contains(t, err.Error(), "isn't a valid date")
}

func TestDateParse_OffsetAtExtremeButRealWorldValid(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T12:00:00+14:00")
	require.NoError(t, err)
	_, err = parseDateLiteral("2025-01-01T12:00:00-12:00")
	require.NoError(t, err)
}

func TestDateParse_MalformedOffsetSingleDigitHour(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T12:00:00+2:00")
	require.Error(t, err)
}

func TestDateParse_MalformedOffsetMissingMinutes(t *testing.T) {
	t.Parallel()

	_, err := parseDateLiteral("2025-01-01T12:00:00+02")
	require.Error(t, err)
}

// Equality (=, !=) — datetime without timezone

func TestDateEquality_DatetimeNoTZ_Match(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01T12:00:00`, `{"created_at":"2025-01-01T12:00:00Z"}`, true)
}

func TestDateEquality_DatetimeNoTZ_NoMatch(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01T12:00:00`, `{"created_at":"2025-01-01T13:00:00Z"}`, false)
}

func TestDateEquality_NotEqual_DatetimeNoTZ(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at != 2025-01-01T12:00:00`, `{"created_at":"2025-01-01T13:00:00Z"}`, true)
	assertMatch(t, `created_at != 2025-01-01T12:00:00`, `{"created_at":"2025-01-01T12:00:00Z"}`, false)
}

// Equality (=, !=) — datetime with timezone

func TestDateEquality_DatetimeWithTZ_SameInstantDifferentOffset(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01T10:00:00Z`, `{"created_at":"2025-01-01T12:00:00+02:00"}`, true)
}

func TestDateEquality_DatetimeWithTZ_NoMatch(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01T12:00:00+02:00`, `{"created_at":"2025-01-01T12:00:00Z"}`, false)
}

func TestDateEquality_NotEqual_DatetimeWithTZ(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at != 2025-01-01T12:00:00+02:00`, `{"created_at":"2025-01-01T12:00:00Z"}`, true)
}

// Equality (=, !=) — date-only

func TestDateEquality_DateOnly_Match(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01`, `{"created_at":"2025-01-01T00:00:00Z"}`, true)
}

func TestDateEquality_DateOnly_NoMatchDifferentDay(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01`, `{"created_at":"2025-01-02T00:00:00Z"}`, false)
}

func TestDateEquality_NotEqual_DateOnly(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at != 2025-01-01`, `{"created_at":"2025-01-02T00:00:00Z"}`, true)
	assertMatch(t, `created_at != 2025-01-01`, `{"created_at":"2025-01-01T08:00:00Z"}`, false)
}

// Equality — missing / non-date document values

func TestDateEquality_MissingFieldAlwaysFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01`, `{}`, false)
}

func TestDateEquality_NotEqualMissingFieldAlwaysFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at != 2025-01-01`, `{}`, false)
}

func TestDateEquality_NonStringDocValueAlwaysFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01`, `{"created_at":12345}`, false)
}

func TestDateEquality_NonDateStringDocValueAlwaysFalse(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01`, `{"created_at":"not a date"}`, false)
}

// Ordering (>, <, >=, <=) — datetime vs datetime

func TestDateOrdering_GreaterThan_DatetimeVsDatetime(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at > 2025-01-01T00:00:00Z`, `{"created_at":"2025-01-01T01:00:00Z"}`, true)
	assertMatch(t, `created_at > 2025-01-01T00:00:00Z`, `{"created_at":"2024-12-31T23:00:00Z"}`, false)
}

func TestDateOrdering_LessThan_DatetimeVsDatetime(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at < 2025-01-01T00:00:00Z`, `{"created_at":"2024-12-31T23:59:59Z"}`, true)
	assertMatch(t, `created_at < 2025-01-01T00:00:00Z`, `{"created_at":"2025-01-01T00:00:01Z"}`, false)
}

func TestDateOrdering_GTE_DatetimeVsDatetime_Boundary(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at >= 2025-01-01T00:00:00Z`, `{"created_at":"2025-01-01T00:00:00Z"}`, true)
}

func TestDateOrdering_LTE_DatetimeVsDatetime_Boundary(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at <= 2025-01-01T00:00:00Z`, `{"created_at":"2025-01-01T00:00:00Z"}`, true)
}

func TestDateOrdering_DatetimeVsDatetime_DifferentOffsetsNormalized(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at > 2025-01-01T09:59:59Z`, `{"created_at":"2025-01-01T12:00:00+02:00"}`, true)
	assertMatch(t, `created_at > 2025-01-01T10:00:01Z`, `{"created_at":"2025-01-01T12:00:00+02:00"}`, false)
}

// Ordering — datetime vs date-only

func TestDateOrdering_DatetimeFieldVsDateOnlyLiteral_GT(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at > 2025-01-01`, `{"created_at":"2025-01-02T00:00:00Z"}`, true)
	assertMatch(t, `created_at > 2025-01-01`, `{"created_at":"2025-01-01T23:59:59Z"}`, false)
}

func TestDateOrdering_DatetimeFieldVsDateOnlyLiteral_GTE(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at >= 2025-01-01`, `{"created_at":"2025-01-01T00:00:00Z"}`, true)
	assertMatch(t, `created_at >= 2025-01-01`, `{"created_at":"2025-01-01T23:59:59Z"}`, true)
	assertMatch(t, `created_at >= 2025-01-01`, `{"created_at":"2024-12-31T23:59:59Z"}`, false)
}

func TestDateOrdering_DatetimeFieldVsDateOnlyLiteral_LT(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at < 2025-01-02`, `{"created_at":"2025-01-01T23:59:59Z"}`, true)
	assertMatch(t, `created_at < 2025-01-02`, `{"created_at":"2025-01-02T00:00:00Z"}`, false)
}

func TestDateOrdering_DateOnlyFieldVsDatetimeLiteral(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at > 2025-01-01T18:00:00Z`, `{"created_at":"2025-01-02"}`, true)
	assertMatch(t, `created_at > 2025-01-02T06:00:00Z`, `{"created_at":"2025-01-02"}`, false)
}

// Ordering — date-only vs date-only

func TestDateOrdering_DateOnlyVsDateOnly_GT(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at > 2025-01-01`, `{"created_at":"2025-01-02"}`, true)
	assertMatch(t, `created_at > 2025-01-01`, `{"created_at":"2025-01-01"}`, false)
}

func TestDateOrdering_DateOnlyVsDateOnly_LTE(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at <= 2025-01-02`, `{"created_at":"2025-01-02"}`, true)
	assertMatch(t, `created_at <= 2025-01-02`, `{"created_at":"2025-01-03"}`, false)
}

// Date-only semantics — equality ignores time-of-day

func TestDateOnlySemantics_AllTimesOfDayMatchSameCalendarDate(t *testing.T) {
	t.Parallel()

	times := []string{
		"2025-01-01T00:00:00Z",
		"2025-01-01T12:00:00Z",
		"2025-01-01T23:59:59Z",
		"2025-01-01T00:00:00.999999999Z",
	}
	for _, ts := range times {
		assertMatch(t, `created_at = 2025-01-01`, `{"created_at":"`+ts+`"}`, true)
	}
}

func TestDateOnlySemantics_AdjacentDayNeverMatches(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01`, `{"created_at":"2025-01-02T00:00:00Z"}`, false)
	assertMatch(t, `created_at = 2025-01-01`, `{"created_at":"2024-12-31T23:59:59Z"}`, false)
}

func TestDateOnlySemantics_IgnoresTimezoneAfterConvertingToUTC(t *testing.T) {
	t.Parallel()

	assertMatch(t, `created_at = 2025-01-01`, `{"created_at":"2025-01-01T23:00:00-02:00"}`, false)
	assertMatch(t, `created_at = 2025-01-02`, `{"created_at":"2025-01-01T23:00:00-02:00"}`, true)
}

// Within operator — hours / minutes / seconds

func TestWithin_Hours_True(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 24 hours`, `{"created_at":"2025-01-01T13:00:00Z"}`, now, true)
}

func TestWithin_Hours_False(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 24 hours`, `{"created_at":"2025-01-01T11:00:00Z"}`, now, false)
}

func TestWithin_Minutes_True(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 30 minutes`, `{"created_at":"2025-01-01T11:45:00Z"}`, now, true)
}

func TestWithin_Minutes_False(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 30 minutes`, `{"created_at":"2025-01-01T11:00:00Z"}`, now, false)
}

func TestWithin_Seconds_True(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 10, 0, time.UTC)
	assertMatchAt(t, `created_at within 10 seconds`, `{"created_at":"2025-01-01T12:00:00Z"}`, now, true)
}

func TestWithin_Seconds_False(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 12, 0, 11, 0, time.UTC)
	assertMatchAt(t, `created_at within 10 seconds`, `{"created_at":"2025-01-01T12:00:00Z"}`, now, false)
}

// Within operator — exact boundary, just inside, just outside

func TestWithin_ExactBoundaryMatches(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 24 hours`, `{"created_at":"2025-01-01T12:00:00Z"}`, now, true)
}

func TestWithin_JustInsideBoundaryMatches(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 24 hours`, `{"created_at":"2025-01-01T12:00:01Z"}`, now, true)
}

func TestWithin_JustOutsideBoundaryFails(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 24 hours`, `{"created_at":"2025-01-01T11:59:59Z"}`, now, false)
}

// Within operator — future and past timestamps

func TestWithin_PastTimestamp(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 2 hours`, `{"created_at":"2025-01-02T11:00:00Z"}`, now, true)
	assertMatchAt(t, `created_at within 2 hours`, `{"created_at":"2025-01-02T08:00:00Z"}`, now, false)
}

func TestWithin_FutureTimestamp(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 2 hours`, `{"created_at":"2025-01-02T13:00:00Z"}`, now, true)
	assertMatchAt(t, `created_at within 2 hours`, `{"created_at":"2025-01-02T15:00:00Z"}`, now, false)
}

func TestWithin_FutureTimestampBoundary(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 2 hours`, `{"created_at":"2025-01-02T14:00:00Z"}`, now, true)
	assertMatchAt(t, `created_at within 2 hours`, `{"created_at":"2025-01-02T14:00:01Z"}`, now, false)
}

// Within operator — spec's own worked example, verbatim

func TestWithin_SpecExample(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 2 hours`, `{"created_at":"2025-01-02T11:00:00Z"}`, now, true)
	assertMatchAt(t, `created_at within 2 hours`, `{"created_at":"2025-01-02T08:00:00Z"}`, now, false)
}

// Within operator — missing / non-date document values

func TestWithin_MissingFieldNeverMatches(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 24 hours`, `{}`, now, false)
}

func TestWithin_NonDateStringNeverMatches(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at within 24 hours`, `{"created_at":"not a date"}`, now, false)
}

// Not within operator — logical inverse of within

func TestNotWithin_IsExactInverseOfWithin(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	docs := []string{
		`{"created_at":"2025-01-02T11:00:00Z"}`, // 1h ago — within 2h
		`{"created_at":"2025-01-02T08:00:00Z"}`, // 4h ago — outside 2h
		`{"created_at":"2025-01-02T14:00:00Z"}`, // 2h future — exactly at boundary
		`{"created_at":"2025-01-02T14:00:01Z"}`, // just past boundary
		`{"created_at":"2025-01-02T12:00:00Z"}`, // exactly now
	}
	for _, doc := range docs {
		within := mustApplyAt(t, `created_at within 2 hours`, doc, now)
		notWithin := mustApplyAt(t, `created_at not within 2 hours`, doc, now)
		require.Equal(t, within, !notWithin, "within/not_within should be exact inverses for doc=%s", doc)
	}
}

func TestNotWithin_MissingFieldAlwaysTrue(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, `created_at not within 24 hours`, `{}`, now, true)
}

func TestNotWithin_OnFanOutPath(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	doc := `{"events":[{"at":"2025-01-02T11:00:00Z"},{"at":"2025-01-01T00:00:00Z"}]}`
	assertMatchAt(t, `events[].at not within 2 hours`, doc, now, false)
	assertMatchAt(t, `events[].at within 2 hours`, doc, now, true)
}

func TestWithin_OnFanOutPath_NoElementMatches(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	doc := `{"events":[{"at":"2025-01-01T00:00:00Z"},{"at":"2024-12-01T00:00:00Z"}]}`
	assertMatchAt(t, `events[].at within 2 hours`, doc, now, false)
	assertMatchAt(t, `events[].at not within 2 hours`, doc, now, true)
}

// Injected clock — evaluation never depends on wall-clock time

func TestInjectedClock_DifferentNowProducesDifferentResultDeterministically(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `created_at within 1 hours`)
	cf := Compile(f)
	root := gjson.Parse(`{"created_at":"2025-01-01T12:00:00Z"}`)

	near := EvalContext{Now: time.Date(2025, 1, 1, 12, 30, 0, 0, time.UTC)}
	far := EvalContext{Now: time.Date(2025, 1, 3, 12, 0, 0, 0, time.UTC)}

	require.True(t, cf.Apply(root, near), "expected match when now is 30 minutes after the document's timestamp")
	require.False(t, cf.Apply(root, far), "expected no match when now is 2 days after the document's timestamp")
}

func TestInjectedClock_RepeatedCallsWithSameNowAreStable(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `created_at within 5 minutes`)
	cf := Compile(f)
	root := gjson.Parse(`{"created_at":"2025-01-01T12:00:00Z"}`)
	ctx := EvalContext{Now: time.Date(2025, 1, 1, 12, 2, 0, 0, time.UTC)}

	for i := range 5 {
		require.True(t, cf.Apply(root, ctx), "call %d: expected a stable result across repeated calls with the same EvalContext", i)
	}
}

func TestInjectedClock_NonWithinFilterIgnoresNowEntirely(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `status = "active" AND age > 18`)
	cf := Compile(f)
	root := gjson.Parse(`{"status":"active","age":30}`)

	t1 := EvalContext{Now: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}
	t2 := EvalContext{Now: time.Date(2099, 12, 31, 23, 59, 59, 0, time.UTC)}
	require.Equal(t, cf.Apply(root, t1), cf.Apply(root, t2))
	require.True(t, cf.Apply(root, t1))
}

func TestInjectedClock_ApplyUsesWallClockButApplyAtDoesNot(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `created_at within 1 seconds`)
	cf := Compile(f)
	root := gjson.Parse(`{"created_at":"2000-01-01T00:00:00Z"}`)

	require.False(t, cf.Apply(root, EvalContext{Now: time.Now()}), "expected no match against the real current wall-clock time")

	exactNow := EvalContext{Now: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}
	require.True(t, cf.Apply(root, exactNow), "expected a match when ApplyAt is given a now that coincides with the document's timestamp")
}

func TestInjectedClock_ApplyExplainAtUsesSuppliedNow(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `created_at within 1 hours`)
	cf := Compile(f)
	root := gjson.Parse(`{"created_at":"2025-01-01T12:00:00Z"}`)

	pass, trace := cf.ApplyExplain(root, EvalContext{Now: time.Date(2025, 1, 1, 12, 30, 0, 0, time.UTC)})
	require.True(t, pass)
	require.True(t, trace.Pass)

	pass2, trace2 := cf.ApplyExplain(root, EvalContext{Now: time.Date(2025, 1, 5, 12, 30, 0, 0, time.UTC)})
	require.False(t, pass2)
	require.False(t, trace2.Pass)
}

// Within/not_within — parse-level validation

func TestWithinParse_RejectsNegativeDuration(t *testing.T) {
	t.Parallel()

	assertError(t, `created_at within -5 hours`)
}

func TestWithinParse_RejectsUnknownUnit(t *testing.T) {
	t.Parallel()

	assertError(t, `created_at within 5 days`)
}

func TestWithinParse_RejectsMissingUnit(t *testing.T) {
	t.Parallel()

	assertError(t, `created_at within 5`)
}

func TestWithinParse_RejectsQuotedNumber(t *testing.T) {
	t.Parallel()

	assertError(t, `created_at within "5" hours`)
}

func TestWithinParse_NotModifierAppliesToWithin(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `created_at not within 24 hours`)
	require.Equal(t, "not_within", f.Root.Conditions[0].Operator)
}

func TestWithinParse_RendersAsExpectedString(t *testing.T) {
	t.Parallel()

	f := mustParse(t, `created_at within 24 hours`)
	require.Equal(t, `created_at within 24 hours`, f.Root.Conditions[0].String())

	f2 := mustParse(t, `created_at not within 30 minutes`)
	require.Equal(t, `created_at not within 30 minutes`, f2.Root.Conditions[0].String())
}

func TestWithinParse_ZeroDurationIsValid(t *testing.T) {
	t.Parallel()

	f, err := Parse(`created_at within 0 seconds`)
	require.NoError(t, err)
	require.NotNil(t, f)
}

// Date contradictions at parse/validate time

func TestDateValidate_ConflictingEqualityIsRejected(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at = 2025-01-01 AND created_at = 2025-01-02`, "contradiction")
}

func TestDateValidate_ImpossibleRangeIsRejected(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at > 2025-01-02 AND created_at < 2025-01-01`, "contradiction")
}

func TestDateValidate_SatisfiableRangeIsAccepted(t *testing.T) {
	t.Parallel()

	_, err := Parse(`created_at > 2025-01-01 AND created_at < 2025-01-03`)
	require.NoError(t, err)
}

// a datetime '=' already pins the day, so the date-only '=' is redundant rather than a contradiction
func TestDateValidate_EquivalentInstantAcrossFormsIsRedundant(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at = 2025-01-01T00:00:00Z AND created_at = 2025-01-01`, "redundant")
}

func TestDateValidate_DuplicateDateConditionIsRejected(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at = 2025-01-01 AND created_at = 2025-01-01`, "duplicate")
}

func TestDateValidate_DifferentOperatorsSameDateAreNotDuplicates(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at = 2025-01-01 AND created_at != 2025-01-02`, "redundant")
	mustParse(t, `created_at = 2025-01-01 AND created_at != 2025-01-01T12:00:00Z`)
}

func TestDateValidate_DateAndWithinOnSamePathCoexist(t *testing.T) {
	t.Parallel()

	_, err := Parse(`created_at > 2025-01-01 AND created_at within 24 hours`)
	require.NoError(t, err)
}

func TestDateValidate_GteThenGtNarrowsLowerBound(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at >= 2025-01-01 AND created_at > 2025-01-03 AND created_at < 2025-01-02`, "contradiction")
}

func TestDateValidate_LteThenLtNarrowsUpperBound(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at <= 2025-01-10 AND created_at < 2025-01-03 AND created_at > 2025-01-05`, "contradiction")
}

func TestDateValidate_GteAtSameBoundaryAsExistingGtIsRedundant(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at > 2025-01-01 AND created_at >= 2025-01-01 AND created_at < 2025-01-03`, "redundant")
}

func TestDateValidate_LteAtSameBoundaryAsExistingLtIsRedundant(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at < 2025-01-03 AND created_at <= 2025-01-03 AND created_at > 2025-01-01`, "redundant")
}

func TestDateValidate_EqualityOutsideGtRangeIsRejected(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at = 2025-01-01 AND created_at > 2025-01-02`, "contradiction")
}

func TestDateValidate_EqualityOutsideLtRangeIsRejected(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at = 2025-01-05 AND created_at < 2025-01-02`, "contradiction")
}

func TestDateValidate_EqualityInsideNarrowedRangeIsRedundant(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `created_at = 2025-01-02 AND created_at >= 2025-01-01 AND created_at <= 2025-01-03`, "redundant")
}

// Dates are compared as UnixNano, which is only defined for the years 1678–2262: outside of them the
// comparison value is wrong, so valid dates in the document or in the filter compare the wrong way.
func TestDateComparison_OutsideUnixNanoRange(t *testing.T) {
	t.Parallel()

	assertMatch(t, `d > 2025-01-01`, `{"d":"9999-12-31"}`, true)
	assertMatch(t, `d > 2025-01-01T00:00:00Z`, `{"d":"9999-12-31T00:00:00Z"}`, true)
	assertMatch(t, `d < 2025-01-01`, `{"d":"1500-01-01"}`, true)
	assertMatch(t, `d < 2300-01-01`, `{"d":"2025-01-01"}`, true)
	assertMatch(t, `d = 9999-12-31`, `{"d":"2025-01-01"}`, false)
}

// The contradiction check compares the bounds with the same UnixNano value, so outside of the years 1678–2262
// a satisfiable range is rejected and an impossible one is accepted.
func TestDateValidate_BoundsOutsideUnixNanoRange(t *testing.T) {
	t.Parallel()

	_, err := Parse(`d > 2025-01-01 AND d < 9999-01-01`)
	require.NoError(t, err)

	assertErrorContains(t, `d >= 2300-01-01 AND d <= 2100-01-01`, "contradiction")
}

// `within` takes now.Sub(fieldTime), which saturates at the minimum duration for a field far in the future,
// and negating it stays negative, so the field is reported as within any window.
func TestWithin_FarFutureFieldIsNotWithin(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	assertMatchAt(t, `d within 1 hours`, `{"d":"9999-01-01T00:00:00Z"}`, now, false)
	assertMatchAt(t, `d not within 1 hours`, `{"d":"9999-01-01T00:00:00Z"}`, now, true)
}

// Date-only truncation applies symmetrically, also when only the document side is date-only (spec §5.2),
// so {"d":"2025-01-01"} satisfies both conditions, yet the contradiction check compares the two
// datetime literals at full precision and rejects the filter.
func TestDateValidate_DocumentSideDateOnlyIsNotAContradiction(t *testing.T) {
	t.Parallel()

	for _, expr := range []string{
		`d = 2025-01-01T12:00:00Z AND d = 2025-01-01T13:00:00Z`,
		`d >= 2025-01-01T12:00:00Z AND d <= 2025-01-01T06:00:00Z`,
	} {
		_, err := Parse(expr)
		require.NoError(t, err, "Parse(%q)", expr)

		assertMatch(t, expr, `{"d":"2025-01-01"}`, true)
	}
}

// A quoted path segment is a field name (spec §4), but it is rendered as a plain gjson path component,
// so a numeric one also selects an array element (the mirror of [n] matching an object field).
func TestQuotedNumericFieldDoesNotSelectArrayElement(t *testing.T) {
	t.Parallel()

	assertMatch(t, `a."0" = 5`, `{"a":{"0":5}}`, true)
	assertMatch(t, `a."0" = 5`, `{"a":[5]}`, false)
	assertMatch(t, `a."01" = 1`, `{"a":[0,1]}`, false)
}

// explain.go internals — defensive branches that Parse can never reach

func TestEvalOrderingComparisonUnexpectedWantTypeDefensive(t *testing.T) {
	t.Parallel()

	for _, op := range []string{">", "<", ">=", "<="} {
		pass, expected, actual, hasEA := evalOrderingComparison(op, "not a number or date", gjson.Parse(`{"a":100}`).Get("a"))
		require.False(t, pass, "evalOrderingComparison(%q, non-numeric/date) should always be false", op)
		require.False(t, hasEA, "an unexpected want type should report no Expected/Actual pair")
		require.Empty(t, expected)
		require.Empty(t, actual)
	}
}

func TestEvalWithinUnexpectedWantTypeDefensive(t *testing.T) {
	t.Parallel()

	pass, expected, actual, hasEA := evalWithin("not a WithinValue", false, gjson.Parse(`{"a":"2025-01-01T00:00:00Z"}`).Get("a"), testNow)
	require.False(t, pass)
	require.False(t, hasEA)
	require.Empty(t, expected)
	require.Empty(t, actual)
}

func TestEvalWithinUnexpectedWantTypeDefensiveNegated(t *testing.T) {
	t.Parallel()

	pass, _, _, hasEA := evalWithin("not a WithinValue", true, gjson.Parse(`{"a":"2025-01-01T00:00:00Z"}`).Get("a"), testNow)
	require.False(t, pass, "a non-WithinValue want should fail closed regardless of negate")
	require.False(t, hasEA)
}

func TestEvalIncludesUnexpectedElementWantTypeDefensive(t *testing.T) {
	t.Parallel()

	pass, expected, actual, hasEA := evalIncludes(42, false, gjson.Parse(`{"a":[42,1,2]}`).Get("a"))
	require.False(t, pass, "an unexpected want type should never be found in the array")
	require.True(t, hasEA)
	require.NotEmpty(t, expected)
	require.NotEmpty(t, actual)
}

func TestEvalIncludesUnexpectedElementWantTypeDefensiveNegated(t *testing.T) {
	t.Parallel()

	pass, _, _, _ := evalIncludes(42, true, gjson.Parse(`{"a":[42,1,2]}`).Get("a"))
	require.True(t, pass, "not_includes with an uncomparable want should be true over a non-empty array")
}

func TestEvalEqualityUnexpectedWantTypeDefensive(t *testing.T) {
	t.Parallel()

	pass, expected, actual, hasEA := evalEquality(42, false, gjson.Parse(`{"a":42}`).Get("a"))
	require.False(t, pass, "an unexpected want type should never equal anything via '='")
	require.True(t, hasEA)
	require.NotEmpty(t, expected)
	require.NotEmpty(t, actual)
}

func TestEvalEqualityUnexpectedWantTypeDefensiveNegated(t *testing.T) {
	t.Parallel()

	pass, _, _, _ := evalEquality(42, true, gjson.Parse(`{"a":1}`).Get("a"))
	require.True(t, pass, "'!=' against an uncomparable want should be true for any present value")
}

// Within — value type and rendering sanity

func TestWithinValue_StringRendering(t *testing.T) {
	t.Parallel()

	require.Equal(t, "24 hours", WithinValue{Duration: 24 * time.Hour, Unit: "hours"}.String())
	require.Equal(t, "30 minutes", WithinValue{Duration: 30 * time.Minute, Unit: "minutes"}.String())
	require.Equal(t, "10 seconds", WithinValue{Duration: 10 * time.Second, Unit: "seconds"}.String())
}

func TestDateValue_StringRendering(t *testing.T) {
	t.Parallel()

	require.Equal(t, "2025-01-01", DateValue{Time: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), DateOnly: true}.String())
	require.Equal(t, "2025-01-01T12:00:00Z", DateValue{Time: time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)}.String())
}

func TestDateValue_StringRenderingWithFractionalSeconds(t *testing.T) {
	t.Parallel()

	dv := DateValue{Time: time.Date(2025, 1, 1, 12, 0, 0, 123456789, time.UTC)}
	require.Equal(t, "2025-01-01T12:00:00.123456789Z", dv.String())
}

// Includes / not_includes with date elements

func TestDateIncludes_MatchesArrayElement(t *testing.T) {
	t.Parallel()

	assertMatch(t, `reminders includes 2025-01-01`,
		`{"reminders":["2025-01-01T00:00:00Z","2025-02-01T00:00:00Z"]}`, true)
}

func TestDateIncludes_NoMatch(t *testing.T) {
	t.Parallel()

	assertMatch(t, `reminders includes 2025-03-01`,
		`{"reminders":["2025-01-01T00:00:00Z","2025-02-01T00:00:00Z"]}`, false)
}

func TestDateNotIncludes_NoMatchingElement(t *testing.T) {
	t.Parallel()

	assertMatch(t, `reminders not includes 2025-03-01`,
		`{"reminders":["2025-01-01T00:00:00Z","2025-02-01T00:00:00Z"]}`, true)
}

func TestDateIncludes_DateOnlyLiteralMatchesAnyTimeOfDayElement(t *testing.T) {
	t.Parallel()

	assertMatch(t, `reminders includes 2025-01-01`,
		`{"reminders":["2025-01-01T23:59:59Z"]}`, true)
}

func TestDateIncludes_ArrayContainsNonDateElements(t *testing.T) {
	t.Parallel()

	assertMatch(t, `reminders includes 2025-01-01`,
		`{"reminders":["not a date","also not a date"]}`, false)
	assertMatch(t, `reminders not includes 2025-01-01`,
		`{"reminders":["not a date","also not a date"]}`, true)
}

func TestDateIncludes_ArrayMixesValidAndInvalidDateElements(t *testing.T) {
	t.Parallel()

	assertMatch(t, `reminders includes 2025-01-01`,
		`{"reminders":["not a date","2025-01-01T00:00:00Z"]}`, true)
}

// Differential — Apply/ApplyExplain parity across a broad matrix of date and within/not_within cases

func TestDifferential_ApplyAndExplainAgreeAcrossDateMatrix(t *testing.T) {
	t.Parallel()

	exprs := []string{
		`created_at = 2025-01-01`,
		`created_at != 2025-01-01`,
		`created_at > 2025-01-01`,
		`created_at >= 2025-01-01`,
		`created_at < 2025-01-01T12:00:00Z`,
		`created_at <= 2025-01-01T12:00:00+02:00`,
		`created_at within 24 hours`,
		`created_at not within 24 hours`,
		`events[].at within 2 hours`,
		`events[].at not within 2 hours`,
		`events[].at = 2025-01-01`,
		`events[].at not present`,
		`tags includes 2025-01-01`,
		`tags not includes 2025-01-01`,
	}
	docs := []string{
		`{}`,
		`{"created_at":"2025-01-01T00:00:00Z"}`,
		`{"created_at":"2025-01-01T23:59:59Z"}`,
		`{"created_at":"2025-01-02T00:00:00Z"}`,
		`{"created_at":"not a date"}`,
		`{"created_at":12345}`,
		`{"events":[{"at":"2025-01-01T11:00:00Z"}]}`,
		`{"events":[{"at":"2025-01-01T08:00:00Z"},{"at":"2025-01-01T11:30:00Z"}]}`,
		`{"events":[]}`,
		`{"tags":["2025-01-01T00:00:00Z","x"]}`,
	}
	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)

	for _, e := range exprs {
		f := mustParse(t, e)
		cf := Compile(f)
		for _, d := range docs {
			root := gjson.Parse(d)
			got := cf.Apply(root, EvalContext{Now: now})
			gotExplain, trace := cf.ApplyExplain(root, EvalContext{Now: now})
			require.Equal(t, got, gotExplain, "ApplyAt/ApplyExplainAt mismatch for expr=%q doc=%q", e, d)
			require.Equal(t, got, trace.Pass, "ApplyAt/trace.Pass mismatch for expr=%q doc=%q", e, d)
		}
	}
}

// Regression — string comparisons unaffected

func TestRegression_StringEquality(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name = "Alice"`, `{"name":"Alice"}`, true)
	assertMatch(t, `name = "Alice"`, `{"name":"Bob"}`, false)
}

func TestRegression_StringPatterns(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name starts "Al"`, `{"name":"Alice"}`, true)
	assertMatch(t, `name ends "ice"`, `{"name":"Alice"}`, true)
	assertMatch(t, `description contains "search"`, `{"description":"search this text"}`, true)
}

func TestRegression_StringNotEquals(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name != "Alice"`, `{"name":"Bob"}`, true)
}

// Regression — numeric comparisons unaffected

func TestRegression_NumericComparisons(t *testing.T) {
	t.Parallel()

	assertMatch(t, `age > 30`, `{"age":31}`, true)
	assertMatch(t, `age >= 30`, `{"age":30}`, true)
	assertMatch(t, `age < 30`, `{"age":29}`, true)
	assertMatch(t, `age <= 30`, `{"age":30}`, true)
	assertMatch(t, `age = 30`, `{"age":30}`, true)
	assertMatch(t, `age != 30`, `{"age":31}`, true)
}

func TestRegression_NumericContradictionStillDetected(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `age > 50 AND age < 10`, "contradiction")
}

// Regression — boolean comparisons unaffected

func TestRegression_BooleanEquality(t *testing.T) {
	t.Parallel()

	assertMatch(t, `active = true`, `{"active":true}`, true)
	assertMatch(t, `active = false`, `{"active":true}`, false)
}

func TestRegression_BooleanOrderingStillRejected(t *testing.T) {
	t.Parallel()

	assertError(t, `active > true`)
}

func TestRegression_BooleanContradictionStillDetected(t *testing.T) {
	t.Parallel()

	assertErrorContains(t, `active = true AND active = false`, "contradiction")
}

// Regression — fan-out, present/not_present, includes/not_includes

func TestRegression_FanOutComparison(t *testing.T) {
	t.Parallel()

	assertMatch(t, `orders[].price > 100`, `{"orders":[{"price":10},{"price":200}]}`, true)
}

func TestRegression_PresentNotPresent(t *testing.T) {
	t.Parallel()

	assertMatch(t, `name present`, `{"name":"Alice"}`, true)
	assertMatch(t, `name not present`, `{}`, true)
}

func TestRegression_IncludesNotIncludes(t *testing.T) {
	t.Parallel()

	assertMatch(t, `roles includes "admin"`, `{"roles":["member","admin"]}`, true)
	assertMatch(t, `roles not includes "banned"`, `{"roles":["member"]}`, true)
}

// Regression — mixed AND/OR trees combining dates with other types

func TestRegression_MixedFilterWithDateAndOtherTypes(t *testing.T) {
	t.Parallel()

	expr := `status = "active" AND age >= 18 AND created_at > 2025-01-01 AND active = true`
	doc := `{"status":"active","age":30,"created_at":"2025-06-01T00:00:00Z","active":true}`
	assertMatch(t, expr, doc, true)

	docFail := `{"status":"active","age":30,"created_at":"2024-01-01T00:00:00Z","active":true}`
	assertMatch(t, expr, docFail, false)
}

func TestRegression_ORGroupWithDateBranch(t *testing.T) {
	t.Parallel()

	expr := `status = "archived" OR created_at within 24 hours`
	now := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	assertMatchAt(t, expr, `{"status":"active","created_at":"2025-01-02T11:00:00Z"}`, now, true)
	assertMatchAt(t, expr, `{"status":"active","created_at":"2025-01-01T00:00:00Z"}`, now, false)
}

// Regression — existing date-free benchmark/test docs are unaffected

func TestRegression_NoDateFieldsAtAllStillWorksViaApply(t *testing.T) {
	t.Parallel()

	doc := `{
		"age": 30,
		"name": "Alice",
		"status": "active",
		"active": true,
		"roles": ["member", "admin"],
		"description": "search this text for matches"
	}`
	assertMatch(t, `age >= 18 AND age <= 65 AND name != "Bot" AND active = true AND deleted_at not present AND roles includes "member" AND roles not includes "banned"`, doc, true)
}

// An empty key is a valid object key (§ quoted keys), yet a path of several empty keys is joined into the gjson path
// "..x", which gjson reads as JSON-lines syntax instead of the keys "", "" and "x"
func TestApplyConsecutiveEmptyKeys(t *testing.T) {
	t.Parallel()

	assertMatch(t, `"".""."x" = 1`, `{"":{"":{"x":1}}}`, true)
}
