package jqf

import (
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

var (
	// alwaysFalse fails closed for an operand type evalIncludes can't
	// handle; it never needs the current time.
	alwaysFalse = func(_ gjson.Result) bool { return false }
)

// This file implements the explain-mode evaluator used by
// [CompiledFilter.ApplyExplain]. It walks the parsed [Filter] tree directly
// rather than the compiled closure tree in compile.go, building a [Trace]
// node at every step recording what was checked, whether it passed, and —
// for a failed leaf — the expected/actual values that explain why.
//
// Keeping this as a separate walker means Apply pays nothing extra, and
// the two evaluators can be tested against each other for parity.
//
// Path resolution reuses compile.go's buildGjsonPath. Every function below
// threads through the context, or only now where evalWithin is all that needs it.

// explainGroup evaluates g against root, mirroring compileGroup/compileAnd/
// compileOr's semantics, and returns the boolean result plus a Trace
// describing the group and everything inside it.
//
// A nil group matches vacuously, reported as a passing "AND" trace node
// with no children.
func explainGroup(g Group, root gjson.Result, ctx EvalContext) (bool, Trace) {
	trace := Trace{Label: g.Logic}

	// Conditions first, then sub-groups, matching compileGroup's ordering.
	results := make([]bool, 0, len(g.Conditions)+len(g.Groups))

	for _, c := range g.Conditions {
		pass, childTrace := explainCondition(c, root, ctx)
		trace.addChild(childTrace)
		results = append(results, pass)
	}
	for _, sub := range g.Groups {
		pass, childTrace := explainGroup(sub, root, ctx)
		trace.addChild(childTrace)
		results = append(results, pass)
	}

	overall := combineLogic(g.Logic, results)
	trace.Pass = overall
	trace.Props = []string{statusLabel(overall)}
	return overall, trace
}

// combineLogic applies AND/OR over results exactly as compileAnd/compileOr
// do: AND requires every result true (vacuously true if empty); OR requires
// at least one true (vacuously false if empty).
func combineLogic(logic string, results []bool) bool {
	if logic == "OR" {
		for _, r := range results {
			if r {
				return true
			}
		}
		return false
	}
	for _, r := range results {
		if !r {
			return false
		}
	}
	return true
}

// statusLabel renders a bool as the "PASS"/"FAIL" property line used
// throughout Trace.Props.
func statusLabel(pass bool) string {
	if pass {
		return "PASS"
	}
	return "FAIL"
}

// explainCondition evaluates a single Condition against root and returns
// the result plus a leaf Trace node labeled "Filter: <condition>", with
// Expected/Actual property lines attached on failure where meaningful.
//
// Mirrors compileConditionPath's dispatch: a fan-out-free path resolves
// once and is checked directly; a fan-out path uses "any element
// satisfies" semantics for positive operators, and the negation of that
// for negated operators (see apply.go's "Fan-out semantics").
func explainCondition(c Condition, root gjson.Result, ctx EvalContext) (bool, Trace) {
	if value, ok := c.Value.(VectorValue); ok {
		return explainVector(c, value, root, ctx)
	}

	label := "Filter: " + c.String()

	hasFan := false
	for _, seg := range c.Path {
		if seg.FanOut {
			hasFan = true
			break
		}
	}

	var pass bool
	var expected, actual string
	var hasEA bool
	if hasFan {
		pass, expected, actual, hasEA = evalFanOut(c.Path, c.Operator, c.Value, root, ctx.Now)
	} else {
		val := resolveLinearPath(c.Path, root)
		pass, expected, actual, hasEA = evalTerminate(c.Operator, c.Value, val, ctx.Now)
	}

	trace := Trace{Label: label, Pass: pass, Props: []string{statusLabel(pass)}}
	if !pass && hasEA {
		trace.withExpectedActual(expectedVerb(c.Operator), expected, actual)
	}
	return pass, trace
}

// resolveLinearPath resolves a fan-out-free path against root, reusing
// compileLinearPath from compile.go so it resolves exactly like the
// compiled evaluator.
func resolveLinearPath(path []PathSegment, root gjson.Result) gjson.Result {
	return compileLinearPath(path)(root)
}

// evalFanOut evaluates a path containing at least one fan-out against
// root, mirroring compileExistsWalker/compileExistsWalkerOrLinear: split
// at the first fan-out, require the target to be a genuine JSON array,
// recurse per element with "any element satisfies the positive operator"
// semantics — negated operators are the logical negation of that, not
// "any element fails".
//
// On a negated operator's failure (some element matched when none
// should), there's no single "the" actual value to show across every
// element, so hasEA is false.
func evalFanOut(path []PathSegment, op string, value any, root gjson.Result, now time.Time) (bool, string, string, bool) {
	positiveOp := op
	negated := false
	switch op {
	case "not_present", "not_includes", "not_starts", "not_ends", "not_contains", "not_within":
		negated = true
		positiveOp = resolvePositiveOp(op)
	}

	exists, sampleVal, sampleHasVal := existsAlongFanOut(path, positiveOp, value, root, now)

	if negated {
		if !exists {
			return true, "", "", false
		}
		// Some element satisfied the positive form when none should have;
		// there's no single representative "actual" across every element.
		return false, "", "", false
	}

	if exists {
		return true, "", "", false
	}
	expected, actual := describeFanOutFailure(positiveOp, value, sampleVal, sampleHasVal)
	return false, expected, actual, true
}

// existsAlongFanOut walks path (which must contain at least one fan-out),
// applying the positiveOp/value check at the end of every branch, and
// reports whether any branch satisfies it. It also returns a resolved
// value from the first branch visited, purely so a failing positive-
// operator condition has some concrete "Actual" to show.
func existsAlongFanOut(path []PathSegment, op string, value any, root gjson.Result, now time.Time) (bool, gjson.Result, bool) {
	for i, seg := range path {
		if seg.FanOut {
			prefix := resolveLinearPath(path[:i], root)
			rest := path[i+1:]

			if !prefix.Exists() || !prefix.IsArray() {
				return false, gjson.Result{}, false
			}

			matched := false
			first := true
			var sample gjson.Result
			hasSample := false
			prefix.ForEach(func(_, elem gjson.Result) bool {
				var elemExists bool
				var elemSample gjson.Result
				var elemHasSample bool
				if containsFanOut(rest) {
					elemExists, elemSample, elemHasSample = existsAlongFanOut(rest, op, value, elem, now)
				} else {
					val := resolveLinearPath(rest, elem)
					elemExists, _, _, _ = evalTerminate(op, value, val, now)
					elemSample, elemHasSample = val, true
				}
				if first {
					sample, hasSample = elemSample, elemHasSample
					first = false
				}
				if elemExists {
					matched = true
					return false // stop iterating, a match is enough
				}
				return true
			})
			return matched, sample, hasSample
		}
	}
	// Unreachable given callers only call this when hasFan was true, but
	// fail closed rather than panic.
	val := resolveLinearPath(path, root)
	pass, _, _, _ := evalTerminate(op, value, val, now)
	return pass, val, true
}

func containsFanOut(path []PathSegment) bool {
	for _, seg := range path {
		if seg.FanOut {
			return true
		}
	}
	return false
}

// evalTerminate checks a single resolved gjson.Result against op/want,
// mirroring compileTerminate's dispatch, and additionally reports the
// expected/actual display strings for a failing check where one is
// meaningful.
//
// hasEA is false for "present"/"not_present", and for any case where
// want's type doesn't match what the operator requires.
func evalTerminate(op string, want any, val gjson.Result, now time.Time) (bool, string, string, bool) {
	switch op {
	case "present":
		return val.Exists(), "", "", false
	case "not_present":
		return !val.Exists(), "", "", false
	case "=":
		return evalEquality(want, false, val)
	case "!=":
		return evalEquality(want, true, val)
	case ">", "<", ">=", "<=":
		return evalOrderingComparison(op, want, val)
	case "includes":
		return evalIncludes(want, false, val)
	case "not_includes":
		return evalIncludes(want, true, val)
	case "starts":
		return evalStringPattern(strings.HasPrefix, want, false, val)
	case "not_starts":
		return evalStringPattern(strings.HasPrefix, want, true, val)
	case "ends":
		return evalStringPattern(strings.HasSuffix, want, false, val)
	case "not_ends":
		return evalStringPattern(strings.HasSuffix, want, true, val)
	case "contains":
		return evalStringPattern(strings.Contains, want, false, val)
	case "not_contains":
		return evalStringPattern(strings.Contains, want, true, val)
	case "within":
		return evalWithin(want, false, val, now)
	case "not_within":
		return evalWithin(want, true, val, now)
	default:
		return false, "", "", false
	}
}

// evalEquality mirrors compileEquality/compileDateEquality: a missing value
// is always false regardless of negate; otherwise it gates on val.Type
// matching want's concrete type before comparing.
func evalEquality(want any, negate bool, val gjson.Result) (bool, string, string, bool) {
	if wd, isDate := want.(DateValue); isDate {
		docVal, ok := parseDocDate(val)
		if !ok {
			return false, wd.String(), describeActual(val), true
		}
		docPoint, wantPoint := comparablePoints(docVal, wd)
		eq := docPoint.Equal(wantPoint)
		if eq != negate {
			return true, "", "", false
		}
		return false, wd.String(), describeActual(val), true
	}

	if !val.Exists() {
		return false, formatValue(want), "<missing>", true
	}
	var eq bool
	switch w := want.(type) {
	case string:
		eq = val.Type == gjson.String && val.Str == w
	case float64:
		eq = val.Type == gjson.Number && val.Num == w
	case bool:
		eq = (val.Type == gjson.True || val.Type == gjson.False) && val.Bool() == w
	default:
		eq = false
	}
	if eq != negate {
		return true, "", "", false
	}
	return false, formatValue(want), describeActual(val), true
}

// evalOrderingComparison mirrors compileOrderingComparison: it dispatches
// to the numeric or date evaluator based on want's concrete type, failing
// closed (no Expected/Actual to show) for any other type.
func evalOrderingComparison(op string, want any, val gjson.Result) (bool, string, string, bool) {
	switch w := want.(type) {
	case float64:
		return evalNumericComparison(op, w, val)
	case DateValue:
		return evalDateComparison(op, w, val)
	default:
		return false, "", "", false
	}
}

// evalNumericComparison mirrors compileNumericComparison.
func evalNumericComparison(op string, w float64, val gjson.Result) (bool, string, string, bool) {
	if val.Type != gjson.Number {
		return false, formatValue(w), describeActual(val), true
	}

	var pass bool
	switch op {
	case ">":
		pass = val.Num > w
	case "<":
		pass = val.Num < w
	case ">=":
		pass = val.Num >= w
	default: // "<="
		pass = val.Num <= w
	}
	if pass {
		return true, "", "", false
	}
	return false, formatValue(w), describeActual(val), true
}

// evalDateComparison mirrors compileDateComparison: the document value
// must resolve to a date, after which both sides are reduced to
// comparable points via comparablePoints before the operator is applied.
func evalDateComparison(op string, want DateValue, val gjson.Result) (bool, string, string, bool) {
	docVal, ok := parseDocDate(val)
	if !ok {
		return false, want.String(), describeActual(val), true
	}
	docPoint, wantPoint := comparablePoints(docVal, want)
	cmp := docPoint.Compare(wantPoint)

	var pass bool
	switch op {
	case ">":
		pass = cmp > 0
	case "<":
		pass = cmp < 0
	case ">=":
		pass = cmp >= 0
	default: // "<="
		pass = cmp <= 0
	}
	if pass {
		return true, "", "", false
	}
	return false, want.String(), describeActual(val), true
}

// evalWithin mirrors compileWithin: the document value must resolve to a
// date, after which the absolute difference between now and that instant
// is compared against the configured duration. A non-date value is always
// negate, matching compileWithin's fallback.
func evalWithin(want any, negate bool, val gjson.Result, now time.Time) (bool, string, string, bool) {
	w, ok := want.(WithinValue)
	if !ok {
		return false, "", "", false
	}
	docVal, ok := parseDocDate(val)
	if !ok {
		return negate, "", "", false
	}
	within := isWithin(docVal.Time, now, w.Duration)
	// Showing both the configured duration and the now-dependent elapsed
	// difference wouldn't make a useful static Expected/Actual pair, so
	// within/not_within reports pass/fail only, like present/not_present.
	return within != negate, "", "", false
}

// evalIncludes mirrors compileIncludes, including the IsArray() gate: a
// missing or non-array value is always false for both includes and
// not_includes.
func evalIncludes(want any, negate bool, val gjson.Result) (bool, string, string, bool) {
	if !val.Exists() || !val.IsArray() {
		return false, formatValue(want), describeActual(val), true
	}

	var elemEq func(elem gjson.Result) bool
	switch w := want.(type) {
	case string:
		elemEq = func(elem gjson.Result) bool { return elem.Type == gjson.String && elem.Str == w }
	case float64:
		elemEq = func(elem gjson.Result) bool { return elem.Type == gjson.Number && elem.Num == w }
	case bool:
		elemEq = func(elem gjson.Result) bool {
			return (elem.Type == gjson.True || elem.Type == gjson.False) && elem.Bool() == w
		}
	case DateValue:
		elemEq = func(elem gjson.Result) bool {
			docVal, ok := parseDocDate(elem)
			if !ok {
				return false
			}
			docPoint, wantPoint := comparablePoints(docVal, w)
			return docPoint.Equal(wantPoint)
		}
	default:
		elemEq = alwaysFalse
	}
	found := existsInArrayElem(val, elemEq)
	if found != negate {
		return true, "", "", false
	}
	return false, formatValue(want), describeActual(val), true
}

// evalStringPattern mirrors compileStringPattern's val.Type == gjson.String
// gate.
func evalStringPattern(matchFn func(s, substr string) bool, want any, negate bool, val gjson.Result) (bool, string, string, bool) {
	w, isStr := want.(string)
	if !isStr {
		return false, "", "", false
	}
	if val.Type != gjson.String {
		return false, w, describeActual(val), true
	}
	if matchFn(val.Str, w) != negate {
		return true, "", "", false
	}
	return false, w, describeActual(val), true
}

// describeActual renders a resolved gjson.Result as a human-readable
// "actual value" string for a failed condition's Trace.
func describeActual(val gjson.Result) string {
	if !val.Exists() {
		return "<missing>"
	}
	switch val.Type {
	case gjson.String:
		return val.Str
	case gjson.Number:
		return formatValue(val.Num)
	case gjson.True, gjson.False:
		return formatValue(val.Bool())
	case gjson.Null:
		return "null"
	default:
		return val.Raw
	}
}

// describeFanOutFailure builds the Expected/Actual pair for a failing
// positive fan-out condition, using a sample element's resolved value as
// "actual" when one was visited, or "<missing>" when the fan-out target
// itself didn't resolve to a non-empty array.
func describeFanOutFailure(op string, want any, sampleVal gjson.Result, hasSample bool) (string, string) {
	expected := ""
	if op != "present" {
		expected = formatValue(want)
	}
	if !hasSample {
		return expected, "<missing>"
	}
	return expected, describeActual(sampleVal)
}

// expectedVerb renders op as the verb shown before the expected value of a
// failed condition, e.g. "=", "starts with", "not includes"
func expectedVerb(op string) string {
	switch op {
	case "starts":
		return "starts with"
	case "not_starts":
		return "not starts with"
	case "ends":
		return "ends with"
	case "not_ends":
		return "not ends with"
	case "not_contains":
		return "not contains"
	case "not_includes":
		return "not includes"
	default:
		return op
	}
}
