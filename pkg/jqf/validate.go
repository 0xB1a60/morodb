package jqf

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// validate runs all post-parse checks on f and returns the first error
// found: duplicate conditions (same path/operator/value appearing more
// than once, even across OR branches) and contradictions (conditions in
// the same AND scope that can never be simultaneously true; OR branches
// are never checked against each other).
func validate(f Filter) error {
	all := collectAll(f.Root)
	if err := checkDuplicates(all); err != nil {
		return err
	}
	if err := checkEmptyNegatedPattern(all); err != nil {
		return err
	}
	if err := checkContradictionsInTree(f.Root); err != nil {
		return err
	}
	return checkWholeFilter(f.Root)
}

// checkEmptyNegatedPattern detects a negated pattern with an empty value, which can never be true: every
// string starts with, ends with and contains "", and anything other than a string fails it too. On a
// fan-out it only says that no element is a string, which some documents satisfy.
func checkEmptyNegatedPattern(all []Condition) error {
	for _, c := range all {
		if v, ok := c.Value.(string); !ok || v != "" || hasFanOut(c.Path) {
			continue
		}
		var verb string
		switch c.Operator {
		case "not_starts":
			verb = "starts with"
		case "not_ends":
			verb = "ends with"
		case "not_contains":
			verb = "contains"
		default:
			continue
		}
		return fmt.Errorf("contradiction: %q can never be true — every string %s \"\", and a value that isn't a string fails it as well",
			c.String(), verb)
	}
	return nil
}

// filterNode is a condition or a group below the root, numbered in the order buildFormula visits them.
type filterNode struct {
	cond        *Condition
	group       *Group
	parentLogic string
}

func (n filterNode) String() string {
	if n.cond != nil {
		return n.cond.String()
	}
	return groupString(*n.group)
}

// groupString renders a group as it could be written, its sub-groups in parentheses.
func groupString(g Group) string {
	var parts []string
	for _, c := range g.Conditions {
		parts = append(parts, c.String())
	}
	for _, sub := range g.Groups {
		parts = append(parts, "("+groupString(sub)+")")
	}
	return strings.Join(parts, " "+g.Logic+" ")
}

func collectNodes(g Group, out *[]filterNode) {
	for i := range g.Conditions {
		*out = append(*out, filterNode{cond: &g.Conditions[i], parentLogic: g.Logic})
	}
	for i := range g.Groups {
		*out = append(*out, filterNode{group: &g.Groups[i], parentLogic: g.Logic})
		collectNodes(g.Groups[i], out)
	}
}

// buildFormula turns g into a formula, with the node numbered target replaced by replacement.
func buildFormula(g Group, target int, replacement formula, next *int) formula {
	f := formula{or: g.Logic == "OR"}
	for _, c := range g.Conditions {
		if *next == target {
			f.kids = append(f.kids, replacement)
		} else {
			f.kids = append(f.kids, leafFormula(c))
		}
		*next++
	}
	for _, sub := range g.Groups {
		id := *next
		*next++
		built := buildFormula(sub, target, replacement, next)
		if id == target {
			built = replacement
		}
		f.kids = append(f.kids, built)
	}
	return f
}

func formulaWith(root Group, target int, replacement formula) formula {
	return buildFormula(root, target, replacement, new(0))
}

// checkWholeFilter decides, across every path and OR group, whether some document matches the filter,
// whether every OR branch can be the one that matches, and whether every condition and group changes what
// the filter matches; a condition that doesn't is redundant.
func checkWholeFilter(root Group) error {
	// one budget for every part keeps the time a huge filter takes bounded
	s := &solver{}
	parts := independentParts(root)
	for _, part := range parts {
		if err := checkFilterPart(s, part, len(parts) == 1); err != nil {
			return err
		}
	}
	return nil
}

// independentParts splits the conditions and groups of an AND root by the top-level field they test: parts
// on different fields can't affect each other, and checking each on its own keeps the search small.
func independentParts(root Group) []Group {
	if root.Logic == "OR" {
		return []Group{root}
	}
	type child struct {
		cond  *Condition
		group *Group
		keys  []string
	}
	var children []child
	for i := range root.Conditions {
		children = append(children, child{cond: &root.Conditions[i], keys: topKeys(Group{Conditions: root.Conditions[i : i+1]})})
	}
	for i := range root.Groups {
		children = append(children, child{group: &root.Groups[i], keys: topKeys(root.Groups[i])})
	}
	part := make([]int, len(children))
	for i := range part {
		part[i] = i
	}
	var find func(i int) int
	find = func(i int) int {
		if part[i] != i {
			part[i] = find(part[i])
		}
		return part[i]
	}
	owner := map[string]int{}
	for i, c := range children {
		for _, k := range c.keys {
			if j, ok := owner[k]; ok {
				part[find(i)] = find(j)
			} else {
				owner[k] = i
			}
		}
	}

	var parts []Group
	index := map[int]int{}
	for i, c := range children {
		p, ok := index[find(i)]
		if !ok {
			p = len(parts)
			index[find(i)] = p
			parts = append(parts, Group{Logic: "AND"})
		}
		if c.cond != nil {
			parts[p].Conditions = append(parts[p].Conditions, *c.cond)
		} else {
			parts[p].Groups = append(parts[p].Groups, *c.group)
		}
	}
	return parts
}

// topKeys returns the first key of every path in g: the parser makes every path start with a key.
func topKeys(g Group) []string {
	var keys []string
	for _, c := range collectAll(g) {
		keys = append(keys, c.Path[0].Key)
	}
	return keys
}

// checkFilterPart checks part, the whole filter when isWhole.
func checkFilterPart(s *solver, part Group, isWhole bool) error {
	whole := formulaWith(part, -1, formula{})
	var nodes []filterNode
	collectNodes(part, &nodes)

	if !s.satisfiableFormula(whole) {
		if len(part.Groups) == 0 {
			return fmt.Errorf("contradiction: %s can never all be true at once", contradictionCore(s, part.Conditions))
		}
		return fmt.Errorf("contradiction: no document can match this filter, whichever branch of each OR group it takes")
	}
	if !s.satisfiableFormula(whole.negate()) {
		if isWhole {
			return fmt.Errorf("always true: this filter matches every document, so it filters nothing")
		}
		return fmt.Errorf("always true: %q matches every document, so it filters nothing — remove it", groupString(part))
	}

	for _, n := range nodes {
		if s.steps > solveBudget {
			// every further question would be answered "satisfiable"
			return nil
		}
		if n.parentLogic != "OR" {
			continue
		}
		branch := formulaWith(Group{Logic: "AND", Conditions: condSlice(n.cond), Groups: groupSlice(n.group)}, -1, formula{})
		if !s.satisfiableFormula(andOf(whole, branch)) {
			return fmt.Errorf("contradiction: %q can never be true together with the rest of the filter, so this OR branch never matches",
				n.String())
		}
	}

	for id, n := range nodes {
		if s.steps > solveBudget {
			return nil
		}
		var redundant bool
		if n.parentLogic == "OR" {
			// dropping a branch the rest of the filter covers matches the same documents
			redundant = !s.satisfiableFormula(andOf(whole, formulaWith(part, id, formulaFalse).negate()))
		} else {
			redundant = !s.satisfiableFormula(andOf(formulaWith(part, id, formulaTrue), whole.negate()))
		}
		if redundant {
			if n.parentLogic == "OR" {
				return fmt.Errorf("redundant condition: %q only matches documents the rest of the filter already matches — remove it",
					n.String())
			}
			return fmt.Errorf("redundant condition: %q always holds when the rest of the filter does — remove it", n.String())
		}
	}
	return nil
}

func condSlice(c *Condition) []Condition {
	if c == nil {
		return nil
	}
	return []Condition{*c}
}

func groupSlice(g *Group) []Group {
	if g == nil {
		return nil
	}
	return []Group{*g}
}

// contradictionCore renders a smallest set of conds that still contradict, dropping each one the others
// contradict without.
func contradictionCore(s *solver, conds []Condition) string {
	core := slices.Clone(conds)
	for i := 0; i < len(core); {
		without := slices.Delete(slices.Clone(core), i, i+1)
		lits := make([]lit, len(without))
		for j, c := range without {
			lits[j] = conditionLit(c)
		}
		if len(without) > 0 && !s.satisfiable(lits, false) {
			core = without
			continue
		}
		i++
	}
	parts := make([]string, len(core))
	for i, c := range core {
		parts[i] = strconv.Quote(c.String())
	}
	return strings.Join(parts, " AND ")
}

// collectAll returns every condition in the subtree rooted at g, recursing
// through both AND and OR sub-groups.
func collectAll(g Group) []Condition {
	all := make([]Condition, len(g.Conditions))
	copy(all, g.Conditions)
	for _, sub := range g.Groups {
		all = append(all, collectAll(sub)...)
	}
	return all
}

// checkDuplicates returns an error if any two conditions in all are
// structurally identical. Detection is global, so duplicates in separate
// OR branches are still caught.
func checkDuplicates(all []Condition) error {
	seen := map[string]bool{}
	for _, c := range all {
		k := condKey(c)
		if seen[k] {
			return fmt.Errorf("duplicate condition: %q appears more than once — each condition only needs to be stated once", c)
		}
		seen[k] = true
	}
	return nil
}

// checkContradictionsInTree walks the group tree checking for
// contradictions within each AND scope; OR sub-groups are visited but
// never compared against each other or their parent.
func checkContradictionsInTree(g Group) error {
	if g.Logic == "AND" {
		conds := collectAndConditions(g)
		byPath := groupByPath(conds)
		for _, pathConds := range byPath {
			if err := checkContradictions(pathConds); err != nil {
				return err
			}
		}
	}
	for _, sub := range g.Groups {
		if err := checkContradictionsInTree(sub); err != nil {
			return err
		}
	}
	return nil
}

// collectAndConditions collects all conditions in the same AND scope as g,
// recursing into nested AND sub-groups but stopping at OR sub-groups (which
// may legally contradict each other).
func collectAndConditions(g Group) []Condition {
	conds := make([]Condition, len(g.Conditions))
	copy(conds, g.Conditions)
	for _, sub := range g.Groups {
		if sub.Logic == "AND" {
			conds = append(conds, collectAndConditions(sub)...)
		}
	}
	return conds
}

func groupByPath(conds []Condition) map[string][]Condition {
	m := map[string][]Condition{}
	for _, c := range conds {
		k := pathKey(c.Path)
		m[k] = append(m[k], c)
	}
	return m
}

// pathKey returns a stable, collision-free string key for a path.
//
// Every segment is separated by a NUL byte (\x00) and prefixed with a type
// tag so that a quoted field name like "[]" or "[0]" cannot collide with a
// real fan-out or array-index segment. A field name is prefixed with its
// byte length, as it may contain a NUL or a tag itself:
//
//	named field  →  \x00k<len>:<name>
//	fan-out      →  \x00[]
//	index        →  \x00[n]
func pathKey(path []PathSegment) string {
	var sb strings.Builder
	for _, seg := range path {
		sb.WriteByte('\x00')
		switch {
		case seg.FanOut:
			sb.WriteString("[]")
		case seg.Index != nil:
			fmt.Fprintf(&sb, "[%d]", *seg.Index)
		default:
			fmt.Fprintf(&sb, "k%d:", len(seg.Key))
			sb.WriteString(seg.Key)
		}
	}
	return sb.String()
}

// condKey returns a stable, collision-free string key for a complete
// condition, used by duplicate detection. The value is encoded with a type
// prefix so distinct types (string "1", number 1.0, bool true...) never
// collide.
func condKey(c Condition) string {
	return fmt.Sprintf("%s|%s|%s", pathKey(c.Path), c.Operator, valueKey(c.Value))
}

// valueKey returns a stable, collision-free string key for a condition
// operand. The value is encoded with a type prefix so distinct types
// (string "1", number 1.0, bool true...) never collide.
func valueKey(value any) string {
	switch v := value.(type) {
	case string:
		return fmt.Sprintf("s:%q", v)
	case float64:
		// -0 equals 0 in every comparison, so both must share a key
		if v == 0 {
			v = 0
		}
		return fmt.Sprintf("f:%g", v)
	case bool:
		return fmt.Sprintf("b:%t", v)
	case DateValue:
		// A date-only value must not collide with a datetime value at the
		// same instant, since they have different comparison semantics.
		// Unix seconds and nanoseconds cover every parseable year, unlike UnixNano.
		return fmt.Sprintf("d:%d.%09d:%t", v.Time.Unix(), v.Time.Nanosecond(), v.DateOnly)
	case WithinValue:
		return fmt.Sprintf("w:%d", v.Duration)
	case VectorValue:
		return fmt.Sprintf("v:%s:%x", v.limitsString(","), v.encoded)
	default:
		return "nil"
	}
}

// literalString renders a condition operand as it is written in a filter.
func literalString(value any) string {
	switch v := value.(type) {
	case string:
		return strconv.Quote(v)
	case DateValue:
		return v.String()
	case WithinValue:
		return v.String()
	default:
		return formatValue(v)
	}
}

// checkContradictions dispatches to the individual contradiction checkers
// for conditions sharing a path within one AND scope.
//
// On a fan-out path every positive condition is satisfied by any element, possibly a different one per
// condition (spec §10), so only a negated condition ("no element satisfies it") can contradict, when the
// element matching a positive condition always matches it too; checks combining positive conditions
// (equality, ranges, patterns, kinds) are skipped.
func checkContradictions(conds []Condition) error {
	if len(conds) < 2 {
		return nil
	}

	fanOut := hasFanOut(conds[0].Path)

	if err := checkPresentNotPresent(conds); err != nil {
		return err
	}
	if fanOut {
		if err := checkIncludesNotIncludes(conds); err != nil {
			return err
		}
		if err := checkStringPatternContradictions(conds, true); err != nil {
			return err
		}
		if err := checkWithinContradiction(conds); err != nil {
			return err
		}
		return checkFanOutNegations(conds)
	}

	if err := checkBoolContradiction(conds); err != nil {
		return err
	}
	if err := checkStringContradiction(conds); err != nil {
		return err
	}
	if err := checkNumericContradiction(conds); err != nil {
		return err
	}
	if err := checkDateContradiction(conds); err != nil {
		return err
	}
	if err := checkEqualityContradiction(conds); err != nil {
		return err
	}
	if err := checkIncludesNotIncludes(conds); err != nil {
		return err
	}
	if err := checkStringPatternContradictions(conds, false); err != nil {
		return err
	}
	if err := checkWithinContradiction(conds); err != nil {
		return err
	}
	if err := checkVectorLengths(conds); err != nil {
		return err
	}
	if err := checkFixedValue(conds); err != nil {
		return err
	}
	if err := checkValueKinds(conds); err != nil {
		return err
	}
	return checkImpliedPatterns(conds)
}

func hasFanOut(path []PathSegment) bool {
	return slices.ContainsFunc(path, func(seg PathSegment) bool {
		return seg.FanOut
	})
}

// checkPresentNotPresent detects: path present AND path not present.
func checkPresentNotPresent(conds []Condition) error {
	var present, notPresent bool
	for _, c := range conds {
		if c.Operator == "present" {
			present = true
		}
		if c.Operator == "not_present" {
			notPresent = true
		}
	}
	if present && notPresent {
		return fmt.Errorf("contradiction: %q says the field must both be present and not be present — pick one",
			pathSegmentsToString(conds[0].Path))
	}
	return nil
}

// checkBoolContradiction detects: path = true AND path = false.
func checkBoolContradiction(conds []Condition) error {
	var seenTrue, seenFalse bool
	for _, c := range conds {
		if c.Operator == "=" {
			if v, ok := c.Value.(bool); ok {
				if v {
					seenTrue = true
				} else {
					seenFalse = true
				}
			}
		}
	}
	if seenTrue && seenFalse {
		return fmt.Errorf("contradiction: %q is required to be both true and false at once, which no document can satisfy",
			pathSegmentsToString(conds[0].Path))
	}
	return nil
}

// checkStringContradiction detects two types of string-equality contradiction:
//   - Two different '=' values on the same path (a field cannot equal two different strings).
//   - An '=' and a '!=' with the same value on the same path.
func checkStringContradiction(conds []Condition) error {
	var eqVals []string
	var neqVals []string

	for _, c := range conds {
		v, ok := c.Value.(string)
		if !ok {
			continue
		}
		switch c.Operator {
		case "=":
			eqVals = append(eqVals, v)
		case "!=":
			neqVals = append(neqVals, v)
		}
	}

	// Two distinct '=' values on the same path are mutually exclusive.
	for i := range eqVals {
		for j := i + 1; j < len(eqVals); j++ {
			if eqVals[i] != eqVals[j] {
				return fmt.Errorf("contradiction: %q can't equal both %q and %q at the same time",
					pathSegmentsToString(conds[0].Path), eqVals[i], eqVals[j])
			}
		}
	}

	// '=' and '!=' with the same value is self-contradictory.
	for _, eq := range eqVals {
		if slices.Contains(neqVals, eq) {
			return fmt.Errorf("contradiction: %q is required to both equal and not equal %q",
				pathSegmentsToString(conds[0].Path), eq)
		}
	}

	return nil
}

// valueKind names the kind of JSON value an '=' operand can match: a date
// literal matches a JSON string, so dates and strings share a kind.
func valueKind(value any) string {
	switch value.(type) {
	case string, DateValue:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	default:
		return ""
	}
}

// checkEqualityContradiction detects, for every value type:
//   - Two '=' values that match different kinds of JSON value (a field holds
//     a single value, so it can't be both a number and a boolean).
//   - An '=' and a '!=' with the same value on the same path.
func checkEqualityContradiction(conds []Condition) error {
	var eqs []Condition
	neqs := map[string]bool{}
	for _, c := range conds {
		switch c.Operator {
		case "=":
			eqs = append(eqs, c)
		case "!=":
			neqs[valueKey(c.Value)] = true
		}
	}

	for i := 1; i < len(eqs); i++ {
		a, b := eqs[0].Value, eqs[i].Value
		if ka, kb := valueKind(a), valueKind(b); ka != kb {
			return fmt.Errorf("contradiction: %q can't equal both %s and %s at the same time — a field holds a single value, which can't be both a %s and a %s",
				pathSegmentsToString(conds[0].Path), literalString(a), literalString(b), ka, kb)
		}
	}

	for _, eq := range eqs {
		if neqs[valueKey(eq.Value)] {
			return fmt.Errorf("contradiction: %q is required to both equal and not equal %s",
				pathSegmentsToString(conds[0].Path), literalString(eq.Value))
		}
		// a datetime '=' also pins the value to its UTC day, which a date-only '!=' of that day rules out;
		// the reverse (date-only '=', datetime '!=') is satisfiable
		if v, ok := eq.Value.(DateValue); ok && !v.DateOnly {
			day := DateValue{Time: dateComparisonValue(DateValue{Time: v.Time, DateOnly: true}), DateOnly: true}
			if neqs[valueKey(day)] {
				return fmt.Errorf("contradiction: %q is required to both equal %s and not equal %s, the day it falls on",
					pathSegmentsToString(conds[0].Path), literalString(eq.Value), day.String())
			}
		}
	}

	return nil
}

// describeRange renders the effective [lo, hi] bound as a short phrase,
// e.g. "greater than 50 and less than 10". Infinite bounds are omitted.
func describeRange(lo float64, loOpen bool, hi float64, hiOpen bool) string {
	var parts []string
	if !math.IsInf(lo, -1) {
		if loOpen {
			parts = append(parts, fmt.Sprintf("greater than %g", lo))
		} else {
			parts = append(parts, fmt.Sprintf("at least %g", lo))
		}
	}
	if !math.IsInf(hi, 1) {
		if hiOpen {
			parts = append(parts, fmt.Sprintf("less than %g", hi))
		} else {
			parts = append(parts, fmt.Sprintf("at most %g", hi))
		}
	}
	return strings.Join(parts, " and ")
}

// checkNumericContradiction detects impossible numeric range constraints
// by computing the tightest effective [lo, hi] bound across all numeric
// conditions on the same path: a conflicting '=' value, an '=' outside the
// range, or lo exceeding hi. '!=' is ignored — it narrows valid values but
// can't make a range impossible on its own.
func checkNumericContradiction(conds []Condition) error {
	type numCond struct {
		op  string
		val float64
	}

	var nums []numCond
	for _, c := range conds {
		v, ok := c.Value.(float64)
		if !ok {
			continue
		}
		switch c.Operator {
		case "=", "!=", ">", "<", ">=", "<=":
			nums = append(nums, numCond{c.Operator, v})
		}
	}

	if len(nums) < 2 {
		return nil
	}

	// Compute the tightest effective range [lo, hi] (open or closed at each end).
	lo := math.Inf(-1)
	hi := math.Inf(1)
	loOpen := false // true means lo is a strict lower bound (>), false means >=
	hiOpen := false // true means hi is a strict upper bound (<), false means <=
	var eqVal *float64

	for _, n := range nums {
		switch n.op {
		case "=":
			if eqVal != nil && *eqVal != n.val {
				return fmt.Errorf("contradiction: %q can't equal both %g and %g at the same time",
					pathSegmentsToString(conds[0].Path), *eqVal, n.val)
			}
			eqVal = &n.val
		case ">":
			if n.val > lo || (n.val == lo && !loOpen) {
				lo = n.val
				loOpen = true
			}
		case ">=":
			if n.val > lo {
				lo = n.val
				loOpen = false
			}
		case "<":
			if n.val < hi || (n.val == hi && !hiOpen) {
				hi = n.val
				hiOpen = true
			}
		case "<=":
			if n.val < hi {
				hi = n.val
				hiOpen = false
			}
		}
	}

	// An '=' value must lie strictly within the effective range.
	if eqVal != nil {
		v := *eqVal
		belowLo := v < lo || (v == lo && loOpen)
		aboveHi := v > hi || (v == hi && hiOpen)
		if belowLo || aboveHi {
			return fmt.Errorf("contradiction: %q = %g is outside its own range constraints — the other conditions on this field require it to be %s",
				pathSegmentsToString(conds[0].Path), v, describeRange(lo, loOpen, hi, hiOpen))
		}
	}

	// The range itself must be satisfiable.
	if lo > hi || (lo == hi && (loOpen || hiOpen)) {
		return fmt.Errorf("contradiction: %q has an impossible numeric range — it would need to be %s, which no number can be",
			pathSegmentsToString(conds[0].Path), describeRange(lo, loOpen, hi, hiOpen))
	}

	return nil
}

// dateComparisonValue reduces a DateValue to the UTC instant it is compared
// at, shared by the compiled comparison (see compileDateComparison) and this
// contradiction check so the two can never disagree. A date-only value is
// truncated to midnight UTC first.
//
// It stays a time.Time rather than UnixNano, which is only defined for the
// years 1678–2262 while a date literal may have any four-digit year.
func dateComparisonValue(d DateValue) time.Time {
	t := d.Time.UTC()
	if d.DateOnly {
		t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	}
	return t
}

// checkDateContradiction mirrors checkNumericContradiction, but turns every
// condition into the range of values a document may take. A document may hold
// a datetime or a date-only value, and date-only truncation applies whenever
// either side is date-only (spec §5.2), so each is checked separately:
//
//   - a datetime document: a date-only literal is compared at day precision,
//     so it stands for its whole UTC day [midnight, next midnight), while a
//     datetime literal stands for a single instant;
//   - a date-only document: every literal is truncated to its UTC day, and
//     the document is a whole day.
//
// The conditions contradict only when neither kind of document can satisfy
// them all. '!=' is ignored, exactly as for numbers.
func checkDateContradiction(conds []Condition) error {
	type bound struct {
		set  bool
		val  time.Time
		open bool
	}
	type interval struct {
		lo, hi bound
	}

	raiseLo := func(iv *interval, val time.Time, open bool) {
		if !iv.lo.set || val.After(iv.lo.val) || (val.Equal(iv.lo.val) && open && !iv.lo.open) {
			iv.lo = bound{set: true, val: val, open: open}
		}
	}
	lowerHi := func(iv *interval, val time.Time, open bool) {
		if !iv.hi.set || val.Before(iv.hi.val) || (val.Equal(iv.hi.val) && open && !iv.hi.open) {
			iv.hi = bound{set: true, val: val, open: open}
		}
	}
	isEmpty := func(iv interval) bool {
		if !iv.lo.set || !iv.hi.set {
			return false
		}
		return iv.lo.val.After(iv.hi.val) || (iv.lo.val.Equal(iv.hi.val) && (iv.lo.open || iv.hi.open))
	}

	var (
		all, eqs       interval // datetime document
		allDay, eqsDay interval // date-only document, closed bounds on whole days
		count          int
		eqCount        int
		eqVal          DateValue // retained only for error-message rendering
		firstEq        DateValue
	)

	for _, c := range conds {
		v, ok := c.Value.(DateValue)
		if !ok {
			continue
		}

		start := dateComparisonValue(v)
		// end of the instants the value stands for: exclusive next midnight for a date-only value,
		// inclusive instant itself for a datetime
		end, endOpen := start, false
		if v.DateOnly {
			end, endOpen = start.AddDate(0, 0, 1), true
		}
		day := dateComparisonValue(DateValue{Time: v.Time, DateOnly: true})

		switch c.Operator {
		case "=":
			raiseLo(&all, start, false)
			lowerHi(&all, end, endOpen)
			raiseLo(&allDay, day, false)
			lowerHi(&allDay, day, false)

			if eqCount == 0 {
				firstEq = v
			}
			eqCount++
			eqVal = v
			raiseLo(&eqs, start, false)
			lowerHi(&eqs, end, endOpen)
			raiseLo(&eqsDay, day, false)
			lowerHi(&eqsDay, day, false)
		case ">":
			if v.DateOnly {
				raiseLo(&all, end, false)
			} else {
				raiseLo(&all, start, true)
			}
			raiseLo(&allDay, day.AddDate(0, 0, 1), false)
		case ">=":
			raiseLo(&all, start, false)
			raiseLo(&allDay, day, false)
		case "<":
			lowerHi(&all, start, true)
			lowerHi(&allDay, day.AddDate(0, 0, -1), false)
		case "<=":
			lowerHi(&all, end, endOpen)
			lowerHi(&allDay, day, false)
		default:
			continue
		}
		count++
	}

	if count < 2 {
		return nil
	}

	if eqCount > 1 && isEmpty(eqs) && isEmpty(eqsDay) {
		return fmt.Errorf("contradiction: %q can't equal both %s and %s at the same time",
			pathSegmentsToString(conds[0].Path), firstEq, eqVal)
	}

	if !isEmpty(all) || !isEmpty(allDay) {
		return nil
	}

	if eqCount > 0 {
		return fmt.Errorf("contradiction: %q = %s is outside its own range constraints — the other date conditions on this field make that value impossible",
			pathSegmentsToString(conds[0].Path), eqVal)
	}

	return fmt.Errorf("contradiction: %q has an impossible date range — no date or time can satisfy all of these conditions at once",
		pathSegmentsToString(conds[0].Path))
}

// checkIncludesNotIncludes detects an 'includes' whose element would also be
// matched by a 'not includes' on the same path: the same value, a string that
// parses as a date matched by a date literal, or a datetime whose UTC day a
// date-only 'not includes' rules out. Different values (e.g. includes "admin"
// AND not includes "banned") are perfectly valid.
func checkIncludesNotIncludes(conds []Condition) error {
	for _, inc := range conds {
		if inc.Operator != "includes" {
			continue
		}
		for _, not := range conds {
			if not.Operator != "not_includes" || !elementImplies(inc.Value, not.Value) {
				continue
			}
			if valueKey(inc.Value) == valueKey(not.Value) {
				return fmt.Errorf("contradiction: %q is required to both include and not include %s",
					pathSegmentsToString(conds[0].Path), literalString(inc.Value))
			}
			return fmt.Errorf("contradiction: %q is required to both include %s and not include %s, which matches that element too",
				pathSegmentsToString(conds[0].Path), literalString(inc.Value), literalString(not.Value))
		}
	}
	return nil
}

// elementImplies reports whether every array element equal to have (as
// 'includes' compares) is also equal to other.
func elementImplies(have, other any) bool {
	if valueKey(have) == valueKey(other) {
		return true
	}
	w, ok := other.(DateValue)
	if !ok {
		return false
	}
	switch h := have.(type) {
	case string:
		d, err := parseDateLiteral(h)
		if err != nil {
			return false
		}
		a, b := comparablePoints(d, w)
		return a.Equal(b)
	case DateValue:
		// a date-only value stands for a whole day, so it implies only the same date-only value
		if h.DateOnly || !w.DateOnly {
			return false
		}
		a, b := comparablePoints(h, w)
		return a.Equal(b)
	}
	return false
}

// checkWithinContradiction detects: path within D AND path not within D for
// the same duration D (matched regardless of which unit it was originally
// written in), mirroring the other negatable-operator contradiction checks.
//
// This does NOT catch two within/not_within conditions with DIFFERENT
// durations that are still jointly unsatisfiable (e.g. "within 1 hours AND
// not within 24 hours") — that needs a subset comparison, a meaningfully
// larger feature; see jqf-spec.md §8.2.7.
func checkWithinContradiction(conds []Condition) error {
	within := map[time.Duration]bool{}
	notWithin := map[time.Duration]bool{}

	for _, c := range conds {
		w, ok := c.Value.(WithinValue)
		if !ok {
			continue
		}
		switch c.Operator {
		case "within":
			within[w.Duration] = true
		case "not_within":
			notWithin[w.Duration] = true
		}
	}

	for d := range within {
		if notWithin[d] {
			return fmt.Errorf("contradiction: %q is required to both be within and not be within %s of the evaluation time — pick one",
				pathSegmentsToString(conds[0].Path), WithinValue{Duration: d, Unit: withinDisplayUnit(d)}.String())
		}
	}

	return nil
}

// withinDisplayUnit picks a unit for rendering a Duration whose original
// (n, unit) spelling has been lost, preferring the largest unit that
// divides it evenly so "1 hours" reads better than "60 minutes".
func withinDisplayUnit(d time.Duration) string {
	switch {
	case d%time.Hour == 0:
		return "hours"
	case d%time.Minute == 0:
		return "minutes"
	default:
		return "seconds"
	}
}

// checkStringPatternContradictions detects impossible combinations of
// starts/ends/contains within one AND scope on the same path: two starts (or
// ends) values that don't share a prefix (or suffix), or a pattern paired
// with its own negation.
// negationsOnly limits the check to a pattern paired with its own negation, for fan-out paths where
// positive patterns may be satisfied by different elements.
func checkStringPatternContradictions(conds []Condition, negationsOnly bool) error {
	var startsVals []string
	var endsVals []string
	var containsVals []string
	var notStartsVals []string
	var notEndsVals []string
	var notContainsVals []string
	for _, c := range conds {
		v, ok := c.Value.(string)
		if !ok {
			continue
		}
		switch c.Operator {
		case "starts":
			startsVals = append(startsVals, v)
		case "ends":
			endsVals = append(endsVals, v)
		case "contains":
			containsVals = append(containsVals, v)
		case "not_starts":
			notStartsVals = append(notStartsVals, v)
		case "not_ends":
			notEndsVals = append(notEndsVals, v)
		case "not_contains":
			notContainsVals = append(notContainsVals, v)
		}
	}

	// Two starts values: the shorter must be a prefix of the longer, otherwise
	// no string can satisfy both simultaneously.
	for i := 0; i < len(startsVals) && !negationsOnly; i++ {
		for j := i + 1; j < len(startsVals); j++ {
			a, b := startsVals[i], startsVals[j]
			if !strings.HasPrefix(a, b) && !strings.HasPrefix(b, a) {
				return fmt.Errorf("contradiction: %q can't start with both %q and %q — no string can start with two different, non-overlapping prefixes",
					pathSegmentsToString(conds[0].Path), a, b)
			}
		}
	}

	// Two ends values: the shorter must be a suffix of the longer.
	for i := 0; i < len(endsVals) && !negationsOnly; i++ {
		for j := i + 1; j < len(endsVals); j++ {
			a, b := endsVals[i], endsVals[j]
			if !strings.HasSuffix(a, b) && !strings.HasSuffix(b, a) {
				return fmt.Errorf("contradiction: %q can't end with both %q and %q — no string can end with two different, non-overlapping suffixes",
					pathSegmentsToString(conds[0].Path), a, b)
			}
		}
	}

	// starts "x" AND not starts "x" on the same path is a contradiction.
	for _, sv := range startsVals {
		if slices.Contains(notStartsVals, sv) {
			return fmt.Errorf("contradiction: %q is required to both start with %q and not start with %q",
				pathSegmentsToString(conds[0].Path), sv, sv)
		}
	}

	// ends "x" AND not ends "x" on the same path is a contradiction.
	for _, sv := range endsVals {
		if slices.Contains(notEndsVals, sv) {
			return fmt.Errorf("contradiction: %q is required to both end with %q and not end with %q",
				pathSegmentsToString(conds[0].Path), sv, sv)
		}
	}

	// contains "x" AND not contains "x" on the same path is a contradiction.
	for _, sv := range containsVals {
		if slices.Contains(notContainsVals, sv) {
			return fmt.Errorf("contradiction: %q is required to both contain %q and not contain %q",
				pathSegmentsToString(conds[0].Path), sv, sv)
		}
	}

	return nil
}

// The kinds of value a field can hold, as a bit set. A string that parses as
// a date is its own kind, since date conditions only ever match those.
const (
	kindMissing uint8 = 1 << iota
	kindNull
	kindBool
	kindNumber
	kindString
	kindDate
	kindArray
	kindObject

	kindAny     = kindMissing | kindNull | kindBool | kindNumber | kindString | kindDate | kindArray | kindObject
	kindPresent = kindAny &^ kindMissing
	kindText    = kindString | kindDate
)

// conditionKinds returns the kinds of value c can be true for on a path without a fan-out.
func conditionKinds(c Condition) uint8 {
	switch c.Operator {
	case "present":
		return kindPresent
	case "not_present":
		return kindMissing
	case "=":
		switch v := c.Value.(type) {
		case float64:
			return kindNumber
		case bool:
			return kindBool
		case string:
			if _, err := parseDateLiteral(v); err == nil {
				return kindDate
			}
			return kindString
		case DateValue:
			return kindDate
		}
	case "!=":
		if _, ok := c.Value.(DateValue); ok {
			return kindDate
		}
		return kindPresent
	case ">", "<", ">=", "<=":
		if _, ok := c.Value.(DateValue); ok {
			return kindDate
		}
		return kindNumber
	case "includes", "not_includes", MetricCosine, MetricEuclidean:
		return kindArray
	case "starts", "ends", "contains", "not_starts", "not_ends", "not_contains":
		return kindText
	case "within":
		return kindDate
	}
	// not_within is true for a missing or non-date value as well
	return kindAny
}

// describeKinds names what a condition with the given kinds requires of the field.
func describeKinds(kinds uint8) string {
	switch kinds {
	case kindMissing:
		return "the field to be missing"
	case kindPresent:
		return "the field to be present"
	case kindBool:
		return "true or false"
	case kindNumber:
		return "a number"
	case kindString:
		return "a string that isn't a date"
	case kindDate:
		return "a date string"
	case kindText:
		return "a string"
	case kindArray:
		return "an array"
	}
	return "some other kind of value"
}

// checkValueKinds detects two conditions that need different kinds of value,
// e.g. "x > 5 AND x starts "a"" or "x = 1 AND x not present". The kinds a
// condition allows are always a single kind, every present kind, every string
// kind or every kind, so two of them disagree whenever all of them do.
func checkValueKinds(conds []Condition) error {
	for i, a := range conds {
		for _, b := range conds[i+1:] {
			ka, kb := conditionKinds(a), conditionKinds(b)
			if ka&kb == 0 {
				return fmt.Errorf("contradiction: %q can't satisfy both %q and %q — the first needs %s, the second %s",
					pathSegmentsToString(conds[0].Path), a.String(), b.String(), describeKinds(ka), describeKinds(kb))
			}
		}
	}
	return nil
}

// fixedValue returns the document value an '=' with a string, number or
// boolean operand pins the field to, or false for any other operand.
func fixedValue(v any) (gjson.Result, bool) {
	switch x := v.(type) {
	case string:
		return gjson.Result{Type: gjson.String, Str: x, Raw: strconv.Quote(x)}, true
	case float64:
		return gjson.Result{Type: gjson.Number, Num: x, Raw: strconv.FormatFloat(x, 'g', -1, 64)}, true
	case bool:
		if x {
			return gjson.Result{Type: gjson.True, Raw: "true"}, true
		}
		return gjson.Result{Type: gjson.False, Raw: "false"}, true
	}
	return gjson.Result{}, false
}

// holdsForSomeNow reports whether c is true for val at some evaluation time:
// only within/not within depend on it, and a date can be as close to or as far
// from the evaluation time as needed.
func holdsForSomeNow(c Condition, val gjson.Result) bool {
	switch c.Operator {
	case "within":
		_, ok := parseDocDate(val)
		return ok
	case "not_within":
		return true
	}
	pass, _, _, _ := evalTerminate(c.Operator, c.Value, val, time.Time{})
	return pass
}

// checkFixedValue detects a condition that the value an '=' pins the field to
// can't satisfy, e.g. "x = "s" AND x not starts "s"". A date literal doesn't
// pin a value, as many strings stand for the same date.
func checkFixedValue(conds []Condition) error {
	for _, eq := range conds {
		if eq.Operator != "=" {
			continue
		}
		val, ok := fixedValue(eq.Value)
		if !ok {
			continue
		}
		for _, c := range conds {
			if !holdsForSomeNow(c, val) {
				return fmt.Errorf("contradiction: %q can't satisfy both %q and %q — the first fixes the value to %s, which the second never matches",
					pathSegmentsToString(conds[0].Path), eq.String(), c.String(), literalString(eq.Value))
			}
		}
	}
	return nil
}

// patternImplies reports whether every string matching the positive pattern
// condition c also matches the pattern op (starts, ends or contains) with
// value want. An empty want is left out, as it matches every string.
func patternImplies(c Condition, op, want string) bool {
	have, ok := c.Value.(string)
	if !ok || want == "" {
		return false
	}
	switch c.Operator {
	case "starts":
		return (op == "starts" && strings.HasPrefix(have, want)) || (op == "contains" && strings.Contains(have, want))
	case "ends":
		return (op == "ends" && strings.HasSuffix(have, want)) || (op == "contains" && strings.Contains(have, want))
	case "contains":
		return op == "contains" && strings.Contains(have, want)
	}
	return false
}

// checkImpliedPatterns detects a negated pattern that a positive one already
// rules out, e.g. "x starts "st" AND x not starts "s"" or
// "x ends "abc" AND x not contains "b"".
func checkImpliedPatterns(conds []Condition) error {
	for _, not := range conds {
		switch not.Operator {
		case "not_starts", "not_ends", "not_contains":
		default:
			continue
		}
		want, _ := not.Value.(string)
		for _, c := range conds {
			if patternImplies(c, resolvePositiveOp(not.Operator), want) {
				return fmt.Errorf("contradiction: %q can't satisfy both %q and %q — every string matching the first also matches %q",
					pathSegmentsToString(conds[0].Path), c.String(), not.String(), Condition{Path: not.Path, Operator: resolvePositiveOp(not.Operator), Value: not.Value}.String())
			}
		}
	}
	return nil
}

// checkFanOutNegations detects, on a fan-out path, a positive condition whose
// matching element would also match the positive form of a negated
// condition, which says that no element does: "orders[].id = 1 AND
// orders[].id not present", "orders[].name starts "ab" AND orders[].name not
// starts "a"".
func checkFanOutNegations(conds []Condition) error {
	for _, not := range conds {
		positive := resolvePositiveOp(not.Operator)
		if positive == not.Operator {
			continue
		}
		for _, c := range conds {
			if resolvePositiveOp(c.Operator) != c.Operator || !elementAlsoMatches(c, positive, not.Value) {
				continue
			}
			return fmt.Errorf("contradiction: %q can't satisfy both %q and %q — an element matching the first also matches %q",
				pathSegmentsToString(conds[0].Path), c.String(), not.String(), Condition{Path: not.Path, Operator: positive, Value: not.Value}.String())
		}
	}
	return nil
}

// elementAlsoMatches reports whether a value that satisfies the positive
// condition c necessarily satisfies op with want too.
func elementAlsoMatches(c Condition, op string, want any) bool {
	if op == "present" {
		// every positive operator needs the value to exist
		return true
	}
	if c.Operator == op && valueKey(c.Value) == valueKey(want) {
		return true
	}
	if val, ok := fixedValue(c.Value); ok && c.Operator == "=" {
		if s, isStr := want.(string); isStr && s == "" {
			return false
		}
		if op == "within" {
			return false
		}
		pass, _, _, _ := evalTerminate(op, want, val, time.Time{})
		return pass
	}
	switch op {
	case "includes":
		return c.Operator == "includes" && elementImplies(c.Value, want)
	case "starts", "ends", "contains":
		s, _ := want.(string)
		return patternImplies(c, op, s)
	}
	return false
}
