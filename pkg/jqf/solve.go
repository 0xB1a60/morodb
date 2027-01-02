package jqf

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// This file decides whether some document satisfies a set of conditions, which validate uses to reject a
// filter, an OR branch or a condition that can never matter. A document is a tree: a key resolves only
// on an object and an index or fan-out only on an array, so every node is solved by trying each kind of
// value it may hold, with its children solved independently below it.
//
// The answer only errs towards "satisfiable", so validate never rejects a filter some document matches:
//   - patterns on a string that parses as a date are only checked against each other, as for any string;
//   - every path gets its own evaluation time for within/not within;
//   - past solveBudget steps every question is answered "satisfiable".

// lit is a condition as the solver sees it, with path relative to the node being solved. On a path with a
// fan-out, a negated operator is kept as its positive form with neg set, as it means that no element
// matches the positive form. On a path without one, a negated operator keeps its own meaning, which isn't
// the complement of the positive form: a missing or mistyped value fails both. neg is also set on the
// condition being negated by a question.
type lit struct {
	path []PathSegment
	cond Condition
	neg  bool
}

func conditionLit(c Condition) lit {
	if hasFanOut(c.Path) {
		if positive := resolvePositiveOp(c.Operator); positive != c.Operator {
			c.Operator = positive
			return lit{path: c.Path, cond: c, neg: true}
		}
	}
	return lit{path: c.Path, cond: c}
}

// holdsOn reports whether l, whose path has ended, holds for val. Only the kinds whose every value gives the
// same answer are passed here, so within/not within don't depend on the evaluation time.
func (l lit) holdsOn(val gjson.Result) bool {
	pass, _, _, _ := evalTerminate(l.cond.Operator, l.cond.Value, val, time.Time{})
	return pass != l.neg
}

// holdsOnMissing reports whether l holds when its path resolves to nothing.
func (l lit) holdsOnMissing() bool {
	if hasFanOut(l.path) {
		// no element at all, so none matches the positive form
		return l.neg
	}
	return l.holdsOn(gjson.Result{})
}

type solver struct {
	steps int
}

// solveBudget bounds the work for one filter, as the questions grow exponentially with nested OR groups and
// with array elements shared by several conditions.
const solveBudget = 200_000

func (s *solver) exhausted() bool {
	s.steps++
	return s.steps > solveBudget
}

var (
	nullValue   = gjson.Result{Type: gjson.Null, Raw: "null"}
	trueValue   = gjson.Result{Type: gjson.True, Raw: "true"}
	falseValue  = gjson.Result{Type: gjson.False, Raw: "false"}
	objectValue = gjson.Parse("{}")
	arrayValue  = gjson.Parse("[]")
	numberValue = gjson.Result{Type: gjson.Number, Num: 0, Raw: "0"}
	textValue   = gjson.Result{Type: gjson.String, Str: "x", Raw: `"x"`}
	dateValue   = gjson.Result{Type: gjson.String, Str: "2025-01-01T00:00:00Z", Raw: `"2025-01-01T00:00:00Z"`}
)

// satisfiable reports whether some value at this node satisfies every lit; a missing value is only
// allowed for allowMissing, as an array element always exists.
func (s *solver) satisfiable(lits []lit, allowMissing bool) bool {
	if s.exhausted() {
		return true
	}

	var own []lit
	keys := map[string][]lit{}
	var keyOrder []string
	var elements []lit
	for _, l := range lits {
		if len(l.path) == 0 {
			own = append(own, l)
			continue
		}
		seg := l.path[0]
		if seg.FanOut || seg.Index != nil {
			elements = append(elements, l)
			continue
		}
		if _, ok := keys[seg.Key]; !ok {
			keyOrder = append(keyOrder, seg.Key)
		}
		rest := l
		rest.path = l.path[1:]
		keys[seg.Key] = append(keys[seg.Key], rest)
	}

	allOnMissing := func(ls []lit) bool {
		for _, l := range ls {
			if !l.holdsOnMissing() {
				return false
			}
		}
		return true
	}
	allOn := func(ls []lit, val gjson.Result) bool {
		for _, l := range ls {
			if !l.holdsOn(val) {
				return false
			}
		}
		return true
	}
	childrenMissing := func() bool {
		if !allOnMissing(elements) {
			return false
		}
		for _, k := range keyOrder {
			if !allOnMissing(keys[k]) {
				return false
			}
		}
		return true
	}

	if allowMissing && allOnMissing(lits) {
		return true
	}
	if !childrenMissing() {
		// only an object or an array has children
		return s.objectSatisfiable(own, keys, keyOrder, elements) || s.arraySatisfiable(own, keys, keyOrder, elements)
	}
	return allOn(own, nullValue) ||
		(allOn(own, trueValue) || allOn(own, falseValue)) ||
		s.numberSatisfiable(own) ||
		s.textSatisfiable(own) ||
		s.objectSatisfiable(own, keys, keyOrder, elements) ||
		s.arraySatisfiable(own, keys, keyOrder, elements)
}

func (s *solver) objectSatisfiable(own []lit, keys map[string][]lit, keyOrder []string, elements []lit) bool {
	for _, l := range own {
		if !l.holdsOn(objectValue) {
			return false
		}
	}
	for _, l := range elements {
		if !l.holdsOnMissing() {
			return false
		}
	}
	for _, k := range keyOrder {
		if !s.satisfiable(keys[k], true) {
			return false
		}
	}
	return true
}

// arraySatisfiable solves an array node: includes/not includes become conditions on its elements, a
// fan-out needs one element per positive condition, each of them and every other element satisfying the
// negated ones, and an index names one element, which exists only while the array is longer than it.
func (s *solver) arraySatisfiable(own []lit, keys map[string][]lit, keyOrder []string, elements []lit) bool {
	for _, k := range keyOrder {
		for _, l := range keys[k] {
			if !l.holdsOnMissing() {
				return false
			}
		}
	}

	var positives, negatives, vectors []lit
	indexed := map[int][]lit{}
	for _, l := range own {
		switch l.cond.Operator {
		case "includes", "not_includes":
			elem := lit{cond: Condition{Operator: "=", Value: l.cond.Value}, neg: l.neg}
			// "not includes" is "includes" negated, but only on an array, which this is
			if l.cond.Operator == "not_includes" {
				elem.neg = !elem.neg
			}
			if elem.neg {
				negatives = append(negatives, elem)
			} else {
				positives = append(positives, elem)
			}
		case MetricCosine, MetricEuclidean:
			vectors = append(vectors, l)
		default:
			if !l.holdsOn(arrayValue) {
				return false
			}
		}
	}
	// that a vector has only numbers is not checked against the conditions on its elements
	if !vectorsSatisfiable(vectors) {
		return false
	}
	for _, l := range elements {
		rest := l
		rest.path = l.path[1:]
		if l.path[0].FanOut {
			if l.neg {
				negatives = append(negatives, rest)
			} else {
				positives = append(positives, rest)
			}
			continue
		}
		i := *l.path[0].Index
		indexed[i] = append(indexed[i], rest)
	}

	// a length up to an index leaves that element and every later one missing, and the longest such length
	// has the most elements free for positive conditions; any length past every index can add an element of
	// its own for each positive condition, as an element can always satisfy the negated ones
	for i := range indexed {
		if s.elementsSatisfiable(indexed, i, true, positives, negatives) {
			return true
		}
	}
	return s.elementsSatisfiable(indexed, 0, false, positives, negatives)
}

// elementsSatisfiable tries an array of n elements, or one longer than every index and as many more as
// needed when !bounded, placing each positive condition on an indexed element or on an element of its own.
func (s *solver) elementsSatisfiable(indexed map[int][]lit, n int, bounded bool, positives, negatives []lit) bool {
	groups := map[int][]lit{}
	free := n
	for i, ls := range indexed {
		if bounded && i >= n {
			for _, l := range ls {
				if !l.holdsOnMissing() {
					return false
				}
			}
			continue
		}
		free--
		groups[i] = append(append([]lit{}, ls...), negatives...)
		if !s.satisfiable(groups[i], false) {
			return false
		}
	}

	var place func(k int, freeGroups [][]lit) bool
	place = func(k int, freeGroups [][]lit) bool {
		if s.exhausted() {
			return true
		}
		if k == len(positives) {
			return true
		}
		p := positives[k]
		if !bounded || len(freeGroups) < free {
			alone := append([]lit{p}, negatives...)
			if s.satisfiable(alone, false) {
				return place(k+1, append(freeGroups, alone))
			}
		}
		for j, g := range freeGroups {
			joined := append(append([]lit{}, g...), p)
			if s.satisfiable(joined, false) {
				next := append([][]lit{}, freeGroups...)
				next[j] = joined
				if place(k+1, next) {
					return true
				}
			}
		}
		for i, g := range groups {
			joined := append(append([]lit{}, g...), p)
			if s.satisfiable(joined, false) {
				groups[i] = joined
				ok := place(k+1, freeGroups)
				groups[i] = g
				if ok {
					return true
				}
			}
		}
		return false
	}
	return place(0, nil)
}

// span is a closed interval of a discrete line of values.
type span[T any] struct {
	lo, hi T
}

type line[T any] struct {
	first, last T
	cmp         func(a, b T) int
	next, prev  func(T) T
}

func (l line[T]) all() []span[T] {
	return []span[T]{{l.first, l.last}}
}

// between returns the values from lo to hi, clipped to the line.
func (l line[T]) between(lo, hi T) []span[T] {
	if l.cmp(lo, l.first) < 0 {
		lo = l.first
	}
	if l.cmp(hi, l.last) > 0 {
		hi = l.last
	}
	if l.cmp(lo, hi) > 0 {
		return nil
	}
	return []span[T]{{lo, hi}}
}

func (l line[T]) complement(spans []span[T]) []span[T] {
	var out []span[T]
	cur, open := l.first, true
	for _, sp := range spans {
		if open && l.cmp(cur, sp.lo) < 0 {
			out = append(out, span[T]{cur, l.prev(sp.lo)})
		}
		if l.cmp(sp.hi, l.last) >= 0 {
			open = false
			break
		}
		cur = l.next(sp.hi)
	}
	if open && l.cmp(cur, l.last) <= 0 {
		out = append(out, span[T]{cur, l.last})
	}
	return out
}

func (l line[T]) intersect(a, b []span[T]) []span[T] {
	var out []span[T]
	for i, j := 0, 0; i < len(a) && j < len(b); {
		lo, hi := a[i].lo, a[i].hi
		if l.cmp(b[j].lo, lo) > 0 {
			lo = b[j].lo
		}
		if l.cmp(b[j].hi, hi) < 0 {
			hi = b[j].hi
		}
		if l.cmp(lo, hi) <= 0 {
			out = append(out, span[T]{lo, hi})
		}
		if l.cmp(a[i].hi, b[j].hi) < 0 {
			i++
		} else {
			j++
		}
	}
	return out
}

// numbers is every finite float64, with -0 the same value as 0.
var numbers = line[float64]{
	first: -math.MaxFloat64,
	last:  math.MaxFloat64,
	cmp: func(a, b float64) int {
		switch {
		case a < b:
			return -1
		case a > b:
			return 1
		}
		return 0
	},
	next: func(x float64) float64 { return math.Nextafter(x, math.Inf(1)) + 0 },
	prev: func(x float64) float64 { return math.Nextafter(x, math.Inf(-1)) + 0 },
}

// comparisonSpans returns the numbers that are <, <=, > or >= v.
func comparisonSpans(op string, v float64) []span[float64] {
	switch op {
	case ">":
		return numbers.between(numbers.next(v), numbers.last)
	case ">=":
		return numbers.between(v, numbers.last)
	case "<":
		return numbers.between(numbers.first, numbers.prev(v))
	}
	// "<="
	return numbers.between(numbers.first, v)
}

func (s *solver) numberSatisfiable(own []lit) bool {
	set := numbers.all()
	for _, l := range own {
		var spans []span[float64]
		v, isNum := l.cond.Value.(float64)
		switch {
		case isNum && l.cond.Operator == "=":
			spans = numbers.between(v, v)
		case isNum && l.cond.Operator == "!=":
			spans = numbers.complement(numbers.between(v, v))
		case isNum && (l.cond.Operator == ">" || l.cond.Operator == ">=" || l.cond.Operator == "<" || l.cond.Operator == "<="):
			spans = comparisonSpans(l.cond.Operator, v)
		default:
			// the answer doesn't depend on which number it is
			if l.holdsOn(numberValue) {
				continue
			}
			return false
		}
		if l.neg {
			spans = numbers.complement(spans)
		}
		set = numbers.intersect(set, spans)
		if len(set) == 0 {
			return false
		}
	}
	return true
}

func timeCmp(a, b time.Time) int {
	return a.Compare(b)
}

// instants is every instant a datetime string can denote, a four-digit year with any offset.
var instants = line[time.Time]{
	first: time.Date(0, 1, 1, 0, 0, 0, 0, time.FixedZone("", 23*3600+59*60)).UTC(),
	last:  time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.FixedZone("", -(23*3600+59*60))).UTC(),
	cmp:   timeCmp,
	next:  func(t time.Time) time.Time { return t.Add(time.Nanosecond) },
	prev:  func(t time.Time) time.Time { return t.Add(-time.Nanosecond) },
}

// days is every date a date-only string can denote, as midnight UTC.
var days = line[time.Time]{
	first: time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC),
	last:  time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC),
	cmp:   timeCmp,
	next:  func(t time.Time) time.Time { return t.AddDate(0, 0, 1) },
	prev:  func(t time.Time) time.Time { return t.AddDate(0, 0, -1) },
}

// dateSpans returns the datetime documents and the date-only documents a date comparison holds for.
// Against a datetime document, a date-only literal compares at day precision, so it stands for its whole
// UTC day; against a date-only document, every literal is reduced to its UTC day (spec §5.2).
func dateSpans(op string, d DateValue) ([]span[time.Time], []span[time.Time]) {
	start := dateComparisonValue(d)
	end := start
	if d.DateOnly {
		end = start.AddDate(0, 0, 1).Add(-time.Nanosecond)
	}
	day := dateComparisonValue(DateValue{Time: d.Time, DateOnly: true})

	switch op {
	case "=":
		return instants.between(start, end), days.between(day, day)
	case "!=":
		return instants.complement(instants.between(start, end)), days.complement(days.between(day, day))
	case ">":
		return instants.between(instants.next(end), instants.last), days.between(days.next(day), days.last)
	case ">=":
		return instants.between(start, instants.last), days.between(day, days.last)
	case "<":
		return instants.between(instants.first, instants.prev(start)), days.between(days.first, days.prev(day))
	}
	// "<="
	return instants.between(instants.first, end), days.between(days.first, day)
}

// withinWindow collects the within/not within conditions on a date: the distance to the evaluation time
// must be at most every within duration and more than every not within duration. The evaluation time is
// free, so any distance can be had.
type withinWindow struct {
	atMost    time.Duration
	hasAtMost bool
	over      time.Duration
	hasOver   bool
}

func (w *withinWindow) add(d time.Duration, within bool) {
	if within {
		if !w.hasAtMost || d < w.atMost {
			w.atMost, w.hasAtMost = d, true
		}
		return
	}
	if !w.hasOver || d > w.over {
		w.over, w.hasOver = d, true
	}
}

func (w *withinWindow) possible() bool {
	return !w.hasAtMost || !w.hasOver || w.over < w.atMost
}

// withinOf returns whether l is a within/not within condition and, if so, whether it requires the date to
// be within its duration.
func withinOf(l lit) (time.Duration, bool, bool) {
	w, ok := l.cond.Value.(WithinValue)
	if !ok {
		return 0, false, false
	}
	return w.Duration, (l.cond.Operator == "within") != l.neg, true
}

// textSatisfiable solves a string node, which either is a date or isn't.
func (s *solver) textSatisfiable(own []lit) bool {
	for _, l := range own {
		if str, ok := fixedString(l); ok {
			return s.fixedTextSatisfiable(own, str)
		}
	}
	return s.plainTextSatisfiable(own) || s.dateTextSatisfiable(own)
}

// fixedString returns the string an '=' (or a negated '!=') pins the value to.
func fixedString(l lit) (string, bool) {
	str, ok := l.cond.Value.(string)
	if !ok {
		return "", false
	}
	if (l.cond.Operator == "=" && !l.neg) || (l.cond.Operator == "!=" && l.neg) {
		return str, true
	}
	return "", false
}

func (s *solver) fixedTextSatisfiable(own []lit, str string) bool {
	val := gjson.Result{Type: gjson.String, Str: str, Raw: `"x"`}
	_, isDate := parseDocDate(val)
	var window withinWindow
	for _, l := range own {
		if d, within, ok := withinOf(l); ok && isDate {
			window.add(d, within)
			continue
		}
		if !l.holdsOn(val) {
			return false
		}
	}
	return window.possible()
}

// plainTextSatisfiable solves a string that isn't a date: besides the patterns, every condition must hold
// for any such string, but the one string an '=' (negated) or a '!=' rules out, as endlessly many others
// satisfy the patterns.
func (s *solver) plainTextSatisfiable(own []lit) bool {
	for _, l := range own {
		if isPattern(l) || l.holdsOn(textValue) {
			continue
		}
		if _, isStr := l.cond.Value.(string); isStr && ((l.cond.Operator == "=" && l.neg) || (l.cond.Operator == "!=" && !l.neg)) {
			continue
		}
		return false
	}
	return patternsSatisfiable(own)
}

func isPattern(l lit) bool {
	switch resolvePositiveOp(l.cond.Operator) {
	case "starts", "ends", "contains":
		return true
	}
	return false
}

// patternsSatisfiable reports whether some string matches every pattern among own. Past the patterns it
// must start and end with, it can hold every string it must contain, each set apart by a character none of
// the patterns use, so the patterns it must not match can only match inside one of those strings.
func patternsSatisfiable(own []lit) bool {
	var prefix, suffix string
	var contains, notStarts, notEnds, notContains []string
	for _, l := range own {
		if !isPattern(l) {
			continue
		}
		str, _ := l.cond.Value.(string)
		positive := resolvePositiveOp(l.cond.Operator)
		if (l.cond.Operator == positive) == l.neg {
			switch positive {
			case "starts":
				notStarts = append(notStarts, str)
			case "ends":
				notEnds = append(notEnds, str)
			default:
				notContains = append(notContains, str)
			}
			continue
		}
		switch positive {
		case "starts":
			if !strings.HasPrefix(str, prefix) && !strings.HasPrefix(prefix, str) {
				return false
			}
			if len(str) > len(prefix) {
				prefix = str
			}
		case "ends":
			if !strings.HasSuffix(str, suffix) && !strings.HasSuffix(suffix, str) {
				return false
			}
			if len(str) > len(suffix) {
				suffix = str
			}
		default:
			contains = append(contains, str)
		}
	}
	for _, n := range notStarts {
		if strings.HasPrefix(prefix, n) {
			return false
		}
	}
	for _, n := range notEnds {
		if strings.HasSuffix(suffix, n) {
			return false
		}
	}
	for _, n := range notContains {
		if strings.Contains(prefix, n) || strings.Contains(suffix, n) {
			return false
		}
		for _, c := range contains {
			if strings.Contains(c, n) {
				return false
			}
		}
	}
	return true
}

// dateTextSatisfiable solves a string that is a date, either a datetime or a date-only one.
func (s *solver) dateTextSatisfiable(own []lit) bool {
	datetimes, dates := instants.all(), days.all()
	var window withinWindow
	for _, l := range own {
		op := l.cond.Operator
		if d, within, ok := withinOf(l); ok {
			window.add(d, within)
			continue
		}
		switch v := l.cond.Value.(type) {
		case DateValue:
			if op == "=" || op == "!=" || op == ">" || op == ">=" || op == "<" || op == "<=" {
				dt, day := dateSpans(op, v)
				if l.neg {
					dt, day = instants.complement(dt), days.complement(day)
				}
				datetimes, dates = instants.intersect(datetimes, dt), days.intersect(dates, day)
				continue
			}
		case string:
			if isPattern(l) {
				// checked together below, as for any string: what a date string can look like isn't
				continue
			}
			if (op == "=" && l.neg) || (op == "!=" && !l.neg) {
				// a datetime can be written many ways, a date-only date one way only
				if d, err := parseDateLiteral(v); err == nil && d.DateOnly {
					day := days.complement(days.between(d.Time, d.Time))
					dates = days.intersect(dates, day)
				}
				continue
			}
		}
		if !l.holdsOn(dateValue) {
			return false
		}
	}
	return (len(datetimes) > 0 || len(dates) > 0) && window.possible() && patternsSatisfiable(own)
}

// formula is a filter, or a question about one, in negation normal form: an AND or an OR of formulas, or a
// single lit. An AND of nothing is true, an OR of nothing false.
type formula struct {
	or   bool
	leaf bool
	kids []formula
	l    lit
	// cond is the condition a leaf comes from, for messages
	cond Condition
}

var (
	formulaTrue  = formula{}
	formulaFalse = formula{or: true}
)

func leafFormula(c Condition) formula {
	return formula{leaf: true, l: conditionLit(c), cond: c}
}

func (f formula) negate() formula {
	if f.leaf {
		f.l.neg = !f.l.neg
		return f
	}
	kids := make([]formula, len(f.kids))
	for i, k := range f.kids {
		kids[i] = k.negate()
	}
	return formula{or: !f.or, kids: kids}
}

func andOf(fs ...formula) formula {
	return formula{kids: fs}
}

// satisfiableFormula reports whether some document makes f true. It picks the conditions every AND needs, then
// a branch of each OR in the order they appear, giving up on a pick as soon as the conditions picked
// contradict. Branches that contradict the picked conditions are dropped first, and an OR left with a single
// branch takes it before any other OR is tried, so a question like "this filter, but not that one" picks a
// branch of the first filter and the second filter's ORs mostly follow from it.
func (s *solver) satisfiableFormula(f formula) bool {
	var walk func(pending []formula, ors []formula, picked []lit) bool
	walk = func(pending []formula, ors []formula, picked []lit) bool {
		var found []formula
		for len(pending) > 0 {
			if s.exhausted() {
				return true
			}
			next := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			switch {
			case next.leaf:
				if !s.satisfiable(append(relatedLits(picked, next.l), next.l), false) {
					return false
				}
				picked = append(slices.Clip(picked), next.l)
			case next.or:
				found = append(found, next)
			default:
				// reversed, so the first kid is taken first
				pending = slices.Clip(pending)
				for _, v := range slices.Backward(next.kids) {
					pending = append(pending, v)
				}
			}
		}
		// the ORs just found come before those left from earlier picks, to finish one branch before the next
		ors = append(found, ors...)
		if len(ors) == 0 {
			return true
		}

		best, bestKids := -1, []formula(nil)
		for i, or := range ors {
			var viable []formula
			for _, k := range or.kids {
				if s.exhausted() {
					return true
				}
				if s.possibleWith(picked, k) {
					viable = append(viable, k)
				}
			}
			if len(viable) == 0 {
				return false
			}
			if best < 0 || (len(viable) == 1 && len(bestKids) > 1) {
				best, bestKids = i, viable
			}
		}
		rest := append(slices.Clone(ors[:best]), ors[best+1:]...)
		for _, k := range bestKids {
			if walk([]formula{k}, rest, picked) {
				return true
			}
		}
		return false
	}
	return walk([]formula{f}, nil, nil)
}

// possibleWith reports whether the conditions f needs right away (itself, or the leaves of an AND) can hold
// together with picked.
func (s *solver) possibleWith(picked []lit, f formula) bool {
	var adds []lit
	switch {
	case f.leaf:
		adds = []lit{f.l}
	case f.or:
		return len(f.kids) > 0
	default:
		for _, k := range f.kids {
			if k.leaf {
				adds = append(adds, k.l)
			}
		}
		if len(adds) == 0 {
			return true
		}
	}
	return s.satisfiable(append(relatedLits(picked, adds...), adds...), false)
}

// relatedLits returns the lits of picked that can clash with adds, for picked lits that hold together: those
// under the same top-level key, as the parser makes every path start with a key.
func relatedLits(picked []lit, adds ...lit) []lit {
	var out []lit
	for _, l := range picked {
		if slices.ContainsFunc(adds, func(a lit) bool { return a.path[0].Key == l.path[0].Key }) {
			out = append(out, l)
		}
	}
	return out
}
