package jqf

import (
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// This file compiles a parsed [Filter] into a tree of closures
// (func(root gjson.Result, ctx EvalContext) bool) once, at [Compile] time, so
// Apply does no operator/value-type/fan-out dispatch of its own.
//
// gjson's "#" fan-out wildcard silently drops array elements where the
// rest of the path doesn't resolve, rather than reporting them as
// present-but-failed — which matters for not_present and other negated
// operators under a fan-out. So fan-out compilation resolves the array via
// gjson, then recurses per element with gjson.Result.Get for the
// remainder of the path.
//
// Every matcher also receives the "current time" for `within`/`not
// within` conditions, supplied by the caller via [CompiledFilter.Apply] —
// nothing here calls time.Now() itself.

// matcher is the compiled form of anything checkable against a JSON
// document: a Condition, a Group, or the Filter root.
type matcher func(root gjson.Result, ctx EvalContext) bool

func compileFilter(f Filter) matcher {
	return compileGroup(f.Root)
}

// compileGroup compiles a Group into a matcher, resolving the AND/OR
// decision and flattening conditions+sub-groups once so evaluation is a
// single tight loop.
//
// Sibling conditions sharing a non-fan-out path prefix of two or more
// segments are bucketed together (see compileConditionGroup) so the
// shared prefix is resolved once per Apply call instead of once per
// condition — gjson.Get re-walks the document from scratch on every call,
// so this avoids redundant descent into the same sub-document.
func compileGroup(g Group) matcher {
	children := compileConditionGroup(g.Conditions, g.Logic)
	for _, sub := range g.Groups {
		children = append(children, compileGroup(sub))
	}

	if g.Logic == "OR" {
		return compileOr(children)
	}
	return compileAnd(children)
}

// compileAnd returns a matcher requiring every child to match,
// short-circuiting on the first failure.
func compileAnd(children []matcher) matcher {
	if len(children) == 1 {
		return children[0]
	}
	return func(root gjson.Result, ctx EvalContext) bool {
		for _, m := range children {
			if !m(root, ctx) {
				return false
			}
		}
		return true
	}
}

// compileOr returns a matcher requiring at least one child to match,
// short-circuiting on the first success.
func compileOr(children []matcher) matcher {
	if len(children) == 1 {
		return children[0]
	}
	return func(root gjson.Result, ctx EvalContext) bool {
		for _, m := range children {
			if m(root, ctx) {
				return true
			}
		}
		return false
	}
}

// --- Shared-prefix condition grouping --------------------------------

// compileConditionGroup compiles sibling conditions (in the same Group,
// combined with parentLogic) into matchers, one per condition, except that
// conditions sharing a common non-fan-out path prefix of at least
// minSharedPrefixLen segments are merged into a single matcher that
// resolves the shared prefix once and evaluates every condition in the
// bucket against that resolved sub-result.
//
// This matters because gjson.Result.Get re-walks the JSON from scratch on
// every call: three conditions on "user.profile.address.city/zip/country"
// would otherwise each independently re-descend through the same
// sub-document. Conditions without a sufficiently long shared prefix are
// compiled individually via compileCondition.
func compileConditionGroup(conds []Condition, parentLogic string) []matcher {
	if len(conds) == 0 {
		return nil
	}

	// a vector is not read from the document, so it does not share the work for a prefix
	var vectors []matcher
	onDocument := make([]Condition, 0, len(conds))
	for _, c := range conds {
		if value, ok := c.Value.(VectorValue); ok {
			vectors = append(vectors, compileVector(c, value))
		} else {
			onDocument = append(onDocument, c)
		}
	}

	buckets, singles := bucketBySharedPrefix(onDocument)
	fanBuckets, singles := bucketBySharedFanOutPrefix(singles)

	children := make([]matcher, 0, len(buckets)+len(fanBuckets)+len(singles)+len(vectors))
	for _, b := range buckets {
		children = append(children, compileSharedPrefixBucket(b, parentLogic))
	}
	for _, b := range fanBuckets {
		children = append(children, compileSharedFanOutBucket(b, parentLogic))
	}
	for _, c := range singles {
		children = append(children, compileCondition(c))
	}
	// last, as comparing vectors is the most work
	return append(children, vectors...)
}

type prefixBucket struct {
	prefix []PathSegment
	conds  []Condition
}

// bucketBySharedPrefix partitions conds into buckets of two or more
// conditions sharing a common non-fan-out prefix of at least
// minSharedPrefixLen segments, plus a leftover slice of conditions that
// don't share a sufficiently long prefix with anything else.
//
// Bucketing is by exact prefix equality on the first minSharedPrefixLen
// segments, not longest-common-prefix across the whole set — simple and
// cheap, while still catching the common case of several conditions
// reaching into the same nested object. Fan-out prefixes are never
// bucketed here; compileExistsWalker handles those separately.
func bucketBySharedPrefix(conds []Condition) ([]prefixBucket, []Condition) {
	type keyed struct {
		key  string
		cond Condition
	}

	ks := make([]keyed, 0, len(conds))
	// minSharedPrefixLen is the minimum number of leading path segments two
	// conditions must share before building a dedicated shared-prefix
	// resolver: a single shared segment saves too little to be worth the
	// extra indirection.
	const minSharedPrefixLen = 2
	for _, c := range conds {
		if !hasLinearPrefix(c.Path, minSharedPrefixLen) {
			continue
		}
		ks = append(ks, keyed{key: pathKey(c.Path[:minSharedPrefixLen]), cond: c})
	}

	// Preserve first-seen order for deterministic compiled output.
	order := make([]string, 0, len(ks))
	grouped := map[string][]Condition{}
	prefixByKey := map[string][]PathSegment{}
	for _, k := range ks {
		if _, ok := grouped[k.key]; !ok {
			order = append(order, k.key)
			prefixByKey[k.key] = k.cond.Path[:minSharedPrefixLen]
		}
		grouped[k.key] = append(grouped[k.key], k.cond)
	}

	var buckets []prefixBucket
	var singles []Condition
	bucketed := map[string]bool{}
	for _, key := range order {
		group := grouped[key]
		if len(group) < 2 {
			continue // a "shared" prefix with only one member saves nothing
		}
		buckets = append(buckets, prefixBucket{prefix: prefixByKey[key], conds: group})
		bucketed[key] = true
	}

	for _, c := range conds {
		if !hasLinearPrefix(c.Path, minSharedPrefixLen) {
			singles = append(singles, c)
			continue
		}
		key := pathKey(c.Path[:minSharedPrefixLen])
		if !bucketed[key] {
			singles = append(singles, c)
		}
	}
	return buckets, singles
}

// hasLinearPrefix reports whether path has at least n leading segments and
// none of those leading n segments is a fan-out.
func hasLinearPrefix(path []PathSegment, n int) bool { //nolint:unparam // the caller owns the prefix length
	if len(path) < n {
		return false
	}
	for i := range n {
		if path[i].FanOut {
			return false
		}
	}
	return true
}

// compileSharedPrefixBucket compiles every condition in b into a single
// matcher: the shared prefix is resolved once, and each condition's
// remaining path is evaluated relative to that resolved sub-result,
// combined according to parentLogic.
//
// A missing/non-object prefix resolves to a non-existent gjson.Result, and
// every per-condition matcher already treats that as "fails to match", so
// no special-casing is needed for an absent prefix.
func compileSharedPrefixBucket(b prefixBucket, parentLogic string) matcher {
	resolvePrefix := compileLinearPath(b.prefix)

	members := make([]matcher, len(b.conds))
	for i, c := range b.conds {
		suffix := c.Path[len(b.prefix):]
		members[i] = compileConditionPath(suffix, c.Operator, c.Value)
	}

	if parentLogic == "OR" {
		return func(root gjson.Result, ctx EvalContext) bool {
			pre := resolvePrefix(root)
			for _, m := range members {
				if m(pre, ctx) {
					return true
				}
			}
			return false
		}
	}
	return func(root gjson.Result, ctx EvalContext) bool {
		pre := resolvePrefix(root)
		for _, m := range members {
			if !m(pre, ctx) {
				return false
			}
		}
		return true
	}
}

// fanOutBucket holds conditions sharing a common path prefix that ends in
// exactly one fan-out segment — e.g. "orders[]". prefix is everything
// before the fan-out (possibly empty) and does NOT include the fan-out
// segment itself; each condition's own suffix (everything after the
// fan-out) is derived per-condition in compileSharedFanOutBucket.
type fanOutBucket struct {
	prefix []PathSegment
	conds  []Condition
}

// fanOutPrefixKey returns the pathKey of everything up to and including the
// first fan-out segment in path (so two conditions are grouped together
// only when both the linear lead-in AND the fan-out position match), the
// index of that fan-out segment itself (fanOutAt — the linear prefix is
// path[:fanOutAt], NOT including the fan-out), and ok=true — or ok=false
// if path has no fan-out, or has more than one fan-out segment anywhere in
// its suffix (multi-fan-out paths are left to the existing per-condition
// compilation, which already handles cross-product "any" semantics
// correctly).
func fanOutPrefixKey(path []PathSegment) (string, int, bool) {
	for i, seg := range path {
		if seg.FanOut {
			for _, rest := range path[i+1:] {
				if rest.FanOut {
					return "", 0, false // multiple fan-outs: leave to existing path
				}
			}
			return pathKey(path[:i+1]), i, true
		}
	}
	return "", 0, false
}

// bucketBySharedFanOutPrefix partitions conds into buckets of two or more
// conditions sharing an identical single-fan-out prefix (e.g. "orders[]"),
// each with a fan-out-free suffix, plus a leftover slice of conditions that
// don't share such a prefix with anything else.
//
// This matters for the same reason bucketBySharedPrefix matters for linear
// prefixes: without it, N conditions sharing "orders[]" each independently
// re-walk and re-parse the entire array from scratch (existsInArray calls
// gjson.Result.Get per element, which re-parses that element's raw JSON).
// Bucketing lets them share one array walk, each tracking its own
// independent "found" state per the fan-out "any" semantics in
// jqf-spec.md §10 — these are NOT combined into a single per-element check,
// since "orders[].price > 100 AND orders[].tags includes \"sale\"" means
// some order satisfies the first condition and some order (possibly a
// different one) satisfies the second, not that some single order
// satisfies both.
func bucketBySharedFanOutPrefix(conds []Condition) ([]fanOutBucket, []Condition) {
	type keyed struct {
		key      string
		fanOutAt int
		cond     Condition
	}

	ks := make([]keyed, 0, len(conds))
	for _, c := range conds {
		key, fanOutAt, ok := fanOutPrefixKey(c.Path)
		if !ok {
			continue
		}
		ks = append(ks, keyed{key: key, fanOutAt: fanOutAt, cond: c})
	}

	order := make([]string, 0, len(ks))
	grouped := map[string][]Condition{}
	fanOutAtByKey := map[string]int{}
	for _, k := range ks {
		if _, ok := grouped[k.key]; !ok {
			order = append(order, k.key)
			fanOutAtByKey[k.key] = k.fanOutAt
		}
		grouped[k.key] = append(grouped[k.key], k.cond)
	}

	var buckets []fanOutBucket
	var singles []Condition
	bucketed := map[string]bool{}
	for _, key := range order {
		group := grouped[key]
		if len(group) < 2 {
			continue // a "shared" fan-out prefix with only one member saves nothing
		}
		fanOutAt := fanOutAtByKey[key]
		buckets = append(buckets, fanOutBucket{
			prefix: group[0].Path[:fanOutAt], // excludes the fan-out segment itself
			conds:  group,
		})
		bucketed[key] = true
	}

	for _, c := range conds {
		key, _, ok := fanOutPrefixKey(c.Path)
		if !ok || !bucketed[key] {
			singles = append(singles, c)
		}
	}
	return buckets, singles
}

// compileSharedFanOutBucket compiles every condition in b into a single
// matcher that resolves the shared linear prefix once, confirms it's a
// genuine JSON array once, and then walks that array exactly once,
// evaluating every member condition's per-element check against each
// element — instead of each condition independently re-walking (and
// re-parsing every element of) the same array.
//
// Each member tracks its own independent "found" flag per the fan-out
// "any"/"none" semantics; negated members (not_includes, not_present, ...)
// require scanning every element (their flag can only be falsified early,
// by finding a positive match), while positive members can stop
// contributing once their flag is set. The walk as a whole stops early
// once every member's outcome is already decided (AND: once every
// remaining member is resolved; OR: as soon as one member's resolved
// outcome is true).
//
// Tradeoff vs. independent per-condition compilation: compiling each
// condition separately lets compileAnd/compileOr short-circuit at the
// condition level — e.g. if the first of three AND'd conditions on the
// same array never matches anything, the second and third conditions'
// walks never run at all. Bucketing trades that away in exchange for one
// shared walk instead of N: a clear win whenever any member actually
// matches something (the common case — see jqf-spec.md §10's examples,
// and BenchmarkApply_SharedFanOutPrefix_*_Realistic), and a bounded,
// linear-not-quadratic cost increase in the pathological case where every
// member in the bucket matches nothing anywhere in the array (see
// BenchmarkApply_SharedFanOutPrefix_AllNeverMatch /
// _FiveNeverMatch) — that pathological case already depends on fragile
// condition-ordering luck in the unbucketed form to look fast, since an
// AND of several never-matching fan-out conditions is itself an unusual
// filter shape in practice.
//
// maxInlineFanOutMembers bounds the size of the on-stack tracking array
// used to avoid a per-Apply-call heap allocation for the common case of a
// handful of conditions sharing one fan-out; buckets larger than that fall
// back to a heap-allocated slice.
func compileSharedFanOutBucket(b fanOutBucket, parentLogic string) matcher {
	resolvePrefix := compileLinearPath(b.prefix)
	wantAll := parentLogic != "OR"

	type member struct {
		resolveSuffix pathResolver // relative to the array element
		terminate     func(val gjson.Result, now time.Time) bool
		negated       bool
	}

	members := make([]member, len(b.conds))
	for i, c := range b.conds {
		suffix := c.Path[len(b.prefix)+1:] // +1 to skip the fan-out segment itself
		op := c.Operator
		negated := false
		switch op {
		case "not_present", "not_includes", "not_starts", "not_ends", "not_contains", "not_within":
			negated = true
			op = resolvePositiveOp(op)
		}
		members[i] = member{
			resolveSuffix: compileLinearPath(suffix),
			terminate:     compileTerminate(op, c.Value),
			negated:       negated,
		}
	}

	// evalMissing handles the case where the fan-out target doesn't
	// resolve to a genuine array (missing, wrong type, etc.) — matching
	// compileExistsWalker's treatment of the same case: every positive
	// condition is false, every negated condition is true.
	evalMissing := func(now time.Time) bool {
		for _, m := range members {
			outcome := m.terminate(gjson.Result{}, now) != m.negated
			if outcome != wantAll {
				return outcome // AND: short-circuit on first false; OR: on first true
			}
		}
		return wantAll
	}

	const maxInlineFanOutMembers = 8
	return func(root gjson.Result, ctx EvalContext) bool {
		now := ctx.Now
		pre := resolvePrefix(root)
		if !pre.Exists() || !pre.IsArray() {
			return evalMissing(now)
		}

		var inline [maxInlineFanOutMembers]bool
		var positiveFound []bool
		if len(members) <= maxInlineFanOutMembers {
			positiveFound = inline[:len(members)]
		} else {
			positiveFound = make([]bool, len(members))
		}
		remaining := len(members)

		// decided/result let the walk report a conclusive outcome the
		// moment one is reached (a negated member's positive form found
		// under AND, or any positive member found under OR), rather than
		// only being able to stop the array walk without an answer.
		decided := false
		result := false

		pre.ForEach(func(_, elem gjson.Result) bool {
			for i := range members {
				if positiveFound[i] {
					continue
				}
				val := members[i].resolveSuffix(elem)
				if !members[i].terminate(val, now) {
					continue
				}
				positiveFound[i] = true
				remaining--
				outcome := !members[i].negated // this member's final outcome, now locked in
				if outcome != wantAll {
					// AND: a false member means the whole bucket is false.
					// OR: a true member means the whole bucket is true.
					decided, result = true, outcome
					return false
				}
			}
			return remaining > 0
		})

		if decided {
			return result
		}
		for i, m := range members {
			outcome := positiveFound[i] != m.negated
			if outcome != wantAll {
				return outcome
			}
		}
		return wantAll
	}
}

// --- Path compilation -------------------------------------------------

// escapeGjsonKey escapes gjson path metacharacters (., *, ?, |, #, \) in a
// field-name component so JQF field names containing them are matched
// literally rather than as path operators.
//
// A leading !, {, [ or @ is escaped as well: at the start of a component gjson
// reads them as a static literal, a multipath, a selector or a modifier.
func escapeGjsonKey(key string) string {
	needsEscape := len(key) != 0 && isGjsonLeadingMeta(key[0])
	for i := range len(key) {
		switch key[i] {
		case '.', '*', '?', '|', '#', '\\':
			needsEscape = true
		}
	}
	if !needsEscape {
		return key
	}
	var sb strings.Builder
	sb.Grow(len(key) + 4)
	for i := range len(key) {
		c := key[i]
		switch c {
		case '.', '*', '?', '|', '#', '\\':
			sb.WriteByte('\\')
		default:
			if i == 0 && isGjsonLeadingMeta(c) {
				sb.WriteByte('\\')
			}
		}
		sb.WriteByte(c)
	}
	return sb.String()
}

// isGjsonLeadingMeta reports whether c has a special meaning to gjson at the
// start of a path component.
func isGjsonLeadingMeta(c byte) bool {
	return c == '!' || c == '{' || c == '[' || c == '@'
}

// buildGjsonPath renders a run of non-fan-out PathSegments into a single
// gjson path string. Named fields are escaped via escapeGjsonKey; indices
// render as decimal numbers. Callers must not pass a FanOut segment.
func buildGjsonPath(segs []PathSegment) string {
	if len(segs) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, seg := range segs {
		if i > 0 {
			sb.WriteByte('.')
		}
		if seg.Index != nil {
			sb.WriteString(strconv.Itoa(*seg.Index))
		} else {
			sb.WriteString(escapeGjsonKey(seg.Key))
		}
	}
	return sb.String()
}

// pathResolver is the compiled form of a fan-out-free path: it resolves
// the path against the document root and returns the gjson.Result there.
type pathResolver func(root gjson.Result) gjson.Result

// compileLinearPath compiles a run of non-fan-out segments into a single
// pathResolver backed by one pre-built gjson path string, so evaluation is
// a single root.Get call. An empty segs resolves to root itself.
//
// gjson resolves a numeric component against an object field and an array
// element alike, so a path with an index segment, or with a field name made
// only of digits, is resolved step by step instead: each index only selects
// from a genuine JSON array and each such field name only from a JSON object.
// An empty field name is resolved as a step of its own too, since joined
// empty components (a path starting with "..") are gjson's JSON-lines syntax.
func compileLinearPath(segs []PathSegment) pathResolver {
	if len(segs) == 0 {
		return func(root gjson.Result) gjson.Result { return root }
	}

	if !slices.ContainsFunc(segs, needsOwnStep) {
		path := buildGjsonPath(segs)
		return func(root gjson.Result) gjson.Result { return root.Get(path) }
	}

	type step struct {
		path    string // a run of named fields, or a single index or digit-only field
		isIndex bool   // the step selects an array element
		isField bool   // the step selects a digit-only or empty object field
	}

	steps := make([]step, 0, len(segs))
	start := 0
	for i, seg := range segs {
		if !needsOwnStep(seg) {
			continue
		}
		if start < i {
			steps = append(steps, step{path: buildGjsonPath(segs[start:i])})
		}
		if seg.Index != nil {
			steps = append(steps, step{path: strconv.Itoa(*seg.Index), isIndex: true})
		} else {
			steps = append(steps, step{path: seg.Key, isField: true})
		}
		start = i + 1
	}
	if start < len(segs) {
		steps = append(steps, step{path: buildGjsonPath(segs[start:])})
	}

	return func(root gjson.Result) gjson.Result {
		cur := root
		for _, st := range steps {
			if st.isIndex && !cur.IsArray() {
				return gjson.Result{}
			}
			if st.isField && !cur.IsObject() {
				return gjson.Result{}
			}
			cur = cur.Get(st.path)
			if !cur.Exists() {
				return gjson.Result{}
			}
		}
		return cur
	}
}

// needsOwnStep reports whether seg is resolved by compileLinearPath as a
// step of its own: an index, a field name made only of digits, which
// gjson would also resolve against an array, or an empty field name.
func needsOwnStep(seg PathSegment) bool {
	if seg.Index != nil || seg.Key == "" {
		return true
	}
	for i := range len(seg.Key) {
		if seg.Key[i] < '0' || seg.Key[i] > '9' {
			return false
		}
	}
	return true
}

// existsWalker is the compiled form of a path containing one or more
// fan-outs, fused with a terminal check. It reports whether at least one
// value reachable by expanding every fan-out satisfies that check.
type existsWalker func(root gjson.Result, now time.Time) bool

// existsInArray reports whether at least one element of arr (already
// confirmed to be a JSON array) satisfies check.
//
// Uses ForEach rather than arr.Array(), which always materializes every
// element into a fresh slice before any check runs. ForEach streams
// elements and stops as soon as check succeeds, so an early match costs
// O(1) visited elements and no allocation.
func existsInArray(arr gjson.Result, now time.Time, check func(val gjson.Result, now time.Time) bool) bool {
	found := false
	arr.ForEach(func(_, value gjson.Result) bool {
		if check(value, now) {
			found = true
			return false // stop iterating
		}
		return true // keep going
	})
	return found
}

// compileExistsWalker compiles path (which must contain at least one
// fan-out) fused with terminate, the per-element check at the end of the
// path. A linear prefix is resolved once, the fan-out target must be a
// genuine JSON array, and the remainder is resolved per element,
// recursively.
//
// terminate receives a gjson.Result whose .Exists() is false whenever a
// step along a branch failed to resolve, plus the "current time" for a
// within/not_within check.
func compileExistsWalker(path []PathSegment, terminate func(val gjson.Result, now time.Time) bool) existsWalker {
	// Split at the first fan-out: linear prefix, the fan-out itself, then
	// the remainder (recursively compiled, may contain further fan-outs).
	for i, seg := range path {
		if seg.FanOut {
			prefix := compileLinearPath(path[:i])
			rest := path[i+1:]

			if len(rest) == 0 {
				// Defensive only — the parser rejects a bare trailing fan-out.
				return func(root gjson.Result, now time.Time) bool {
					cur := prefix(root)
					if !cur.Exists() || !cur.IsArray() {
						return terminate(gjson.Result{}, now)
					}
					return existsInArray(cur, now, terminate)
				}
			}

			// Compiled once, recursively, fused with the same terminate
			// check — handles multiple fan-outs via cross-product "any".
			restWalk := compileExistsWalkerOrLinear(rest, terminate)

			return func(root gjson.Result, now time.Time) bool {
				cur := prefix(root)
				if !cur.Exists() || !cur.IsArray() {
					return terminate(gjson.Result{}, now)
				}
				return existsInArray(cur, now, restWalk)
			}
		}
	}
	// No fan-out found — shouldn't happen given how callers split, but
	// fall back to a linear resolve + terminate rather than panic.
	resolve := compileLinearPath(path)
	return func(root gjson.Result, now time.Time) bool {
		return terminate(resolve(root), now)
	}
}

// compileExistsWalkerOrLinear compiles path fused with terminate,
// dispatching to compileExistsWalker if path still has a fan-out, or to a
// plain linear resolve+terminate otherwise. Used for the remainder after
// the first fan-out, which may or may not contain further fan-outs.
//
// The walker returned here is called with the *element* gjson.Result as
// its root, not the document root, so per-element recursion falls out
// naturally from reusing the same compiled resolvers/walkers.
func compileExistsWalkerOrLinear(path []PathSegment, terminate func(val gjson.Result, now time.Time) bool) existsWalker {
	for _, seg := range path {
		if seg.FanOut {
			return compileExistsWalker(path, terminate)
		}
	}
	resolve := compileLinearPath(path)
	return func(root gjson.Result, now time.Time) bool {
		return terminate(resolve(root), now)
	}
}

// --- Condition compilation ---------------------------------------------

// compileCondition compiles a single Condition into a matcher; a thin
// wrapper over compileConditionPath using the condition's own full path.
// The split lets compileConditionGroup reuse the same handling for a
// suffix path relative to an already-resolved shared prefix.
func compileCondition(c Condition) matcher {
	return compileConditionPath(c.Path, c.Operator, c.Value)
}

// compileConditionPath compiles a path/operator/value triple into a
// matcher, fully specializing on the operator and operand type so
// evaluation involves no runtime dispatch.
//
// path is relative to whatever gjson.Result the returned matcher is called
// with — the document root for a top-level condition, or an
// already-resolved shared prefix when called from compileConditionGroup.
func compileConditionPath(path []PathSegment, op string, value any) matcher {
	hasFan := false
	for _, seg := range path {
		if seg.FanOut {
			hasFan = true
			break
		}
	}

	if !hasFan {
		resolve := compileLinearPath(path)
		terminate := compileTerminate(op, value)
		return func(root gjson.Result, ctx EvalContext) bool {
			return terminate(resolve(root), ctx.Now)
		}
	}

	// "not_X" is compiled as the negation of an "exists X" walker built
	// from the positive operator: any element satisfies X; not_X is true
	// iff no element does.
	positiveOp := op
	negated := false
	switch op {
	case "not_present", "not_includes", "not_starts", "not_ends", "not_contains", "not_within":
		negated = true
		positiveOp = resolvePositiveOp(op)
	}

	terminate := compileTerminate(positiveOp, value)
	walk := compileExistsWalker(path, terminate)
	if negated {
		return func(root gjson.Result, ctx EvalContext) bool { return !walk(root, ctx.Now) }
	}
	return func(root gjson.Result, ctx EvalContext) bool { return walk(root, ctx.Now) }
}

func resolvePositiveOp(op string) string {
	switch op {
	case "not_present":
		return "present"
	case "not_includes":
		return "includes"
	case "not_starts":
		return "starts"
	case "not_ends":
		return "ends"
	case "not_contains":
		return "contains"
	case "not_within":
		return "within"
	}
	return op
}

// compileTerminate compiles the operator/value pair into a closure that
// checks a single resolved gjson.Result — the leaf-level check shared by
// both the linear-path case and the fan-out case (called once per
// candidate element). now is only consulted by within/not_within; every
// other returned closure ignores it.
func compileTerminate(op string, want any) func(val gjson.Result, now time.Time) bool {
	switch op {
	case "present":
		return func(val gjson.Result, _ time.Time) bool { return val.Exists() }
	case "not_present":
		return func(val gjson.Result, _ time.Time) bool { return !val.Exists() }
	case "=":
		return compileEquality(want, false)
	case "!=":
		return compileEquality(want, true)
	case ">", "<", ">=", "<=":
		return compileOrderingComparison(op, want)
	case "includes":
		return compileIncludes(want, false)
	case "not_includes":
		return compileIncludes(want, true)
	case "starts":
		return wrapStringPattern(compileStringPattern(strings.HasPrefix, want, false))
	case "not_starts":
		return wrapStringPattern(compileStringPattern(strings.HasPrefix, want, true))
	case "ends":
		return wrapStringPattern(compileStringPattern(strings.HasSuffix, want, false))
	case "not_ends":
		return wrapStringPattern(compileStringPattern(strings.HasSuffix, want, true))
	case "contains":
		return wrapStringPattern(compileStringPattern(strings.Contains, want, false))
	case "not_contains":
		return wrapStringPattern(compileStringPattern(strings.Contains, want, true))
	case "within":
		return compileWithin(want, false)
	case "not_within":
		return compileWithin(want, true)
	default:
		log.Panicf("BUG: op: %s is not supported", op)
		return nil
	}
}

// wrapStringPattern adapts a (val gjson.Result) bool closure to the (val,
// now) bool shape every compileTerminate branch must return, by ignoring
// now.
func wrapStringPattern(fn func(val gjson.Result) bool) func(val gjson.Result, now time.Time) bool {
	return func(val gjson.Result, _ time.Time) bool { return fn(val) }
}

// compileEquality compiles "=" (negate=false) or "!=" (negate=true)
// against want, specializing on want's concrete type.
//
// A missing path is always false for both "=" and "!=". Once existence is
// confirmed, each branch gates on val.Type rather than gjson's coercing
// accessors (val.Bool(), val.Num) — e.g. the JSON string "true" reports
// Bool() == true — so a JSON string can never satisfy a numeric or boolean
// comparison.
//
// For a DateValue want, the document side must be a JSON string that
// parses as a date; a string that isn't a valid date is "doesn't match".
func compileEquality(want any, negate bool) func(val gjson.Result, now time.Time) bool {
	switch w := want.(type) {
	case string:
		return func(val gjson.Result, _ time.Time) bool {
			if !val.Exists() {
				return false
			}
			eq := val.Type == gjson.String && val.Str == w
			return eq != negate
		}
	case float64:
		return func(val gjson.Result, _ time.Time) bool {
			if !val.Exists() {
				return false
			}
			eq := val.Type == gjson.Number && val.Num == w
			return eq != negate
		}
	case bool:
		return func(val gjson.Result, _ time.Time) bool {
			if !val.Exists() {
				return false
			}
			eq := (val.Type == gjson.True || val.Type == gjson.False) && val.Bool() == w
			return eq != negate
		}
	case DateValue:
		return compileDateEquality(w, negate)
	default:
		return func(val gjson.Result, _ time.Time) bool {
			if !val.Exists() {
				return false
			}
			return negate // val exists but want has no comparable type — never equal
		}
	}
}

// parseDocDate resolves val as a date: it must be a JSON string that
// parses via parseDateLiteral. ok is false whenever val doesn't exist,
// isn't a string, or isn't a valid date literal.
func parseDocDate(val gjson.Result) (DateValue, bool) {
	if !val.Exists() || val.Type != gjson.String {
		return DateValue{}, false
	}
	dv, err := parseDateLiteral(val.Str)
	if err != nil {
		return DateValue{}, false
	}
	return dv, true
}

// comparablePoints reduces a pair of DateValues to the two int64 points
// that should be compared, applying the date-only truncation rule:
// whenever either side is date-only, both sides are truncated to midnight
// UTC of their own calendar date first.
//
// This is the single source of truth for that rule; compileDateEquality,
// compileDateComparison, and checkDateContradiction's dateComparisonValue
// all reduce to it, so the three can never disagree.
func comparablePoints(a, b DateValue) (time.Time, time.Time) {
	dateOnly := a.DateOnly || b.DateOnly
	return dateComparisonValue(DateValue{Time: a.Time, DateOnly: dateOnly}),
		dateComparisonValue(DateValue{Time: b.Time, DateOnly: dateOnly})
}

// compileDateEquality compiles "=" (negate=false) or "!=" (negate=true)
// against a DateValue operand. A document value that doesn't resolve to a
// date (via parseDocDate) is always false, for both operators.
func compileDateEquality(want DateValue, negate bool) func(val gjson.Result, now time.Time) bool {
	return func(val gjson.Result, _ time.Time) bool {
		docVal, ok := parseDocDate(val)
		if !ok {
			return false
		}
		docPoint, wantPoint := comparablePoints(docVal, want)
		eq := docPoint.Equal(wantPoint)
		return eq != negate
	}
}

// compileOrderingComparison compiles >, <, >=, <= against either a float64
// or a DateValue operand — the only types the parser produces for these
// operators. An unexpected want type fails closed rather than panicking.
func compileOrderingComparison(op string, want any) func(val gjson.Result, now time.Time) bool {
	switch w := want.(type) {
	case float64:
		return compileNumericComparison(op, w)
	case DateValue:
		return compileDateComparison(op, w)
	default:
		return alwaysFalseNow
	}
}

// compileNumericComparison compiles >, <, >=, <= against a float64 operand.
func compileNumericComparison(op string, w float64) func(val gjson.Result, now time.Time) bool {
	switch op {
	case ">":
		return func(val gjson.Result, _ time.Time) bool { return val.Type == gjson.Number && val.Num > w }
	case "<":
		return func(val gjson.Result, _ time.Time) bool { return val.Type == gjson.Number && val.Num < w }
	case ">=":
		return func(val gjson.Result, _ time.Time) bool { return val.Type == gjson.Number && val.Num >= w }
	default: // "<="
		return func(val gjson.Result, _ time.Time) bool { return val.Type == gjson.Number && val.Num <= w }
	}
}

// compileDateComparison compiles >, <, >=, <= against a DateValue operand.
// Both sides are reduced to comparable points via comparablePoints
// before the operator is applied as a plain integer comparison.
func compileDateComparison(op string, want DateValue) func(val gjson.Result, now time.Time) bool {
	return func(val gjson.Result, _ time.Time) bool {
		docVal, ok := parseDocDate(val)
		if !ok {
			return false
		}
		docPoint, wantPoint := comparablePoints(docVal, want)
		cmp := docPoint.Compare(wantPoint)
		switch op {
		case ">":
			return cmp > 0
		case "<":
			return cmp < 0
		case ">=":
			return cmp >= 0
		default: // "<="
			return cmp <= 0
		}
	}
}

// compileWithin compiles "within" (negate=false) or "not_within"
// (negate=true) against a WithinValue operand. A match requires the
// document-side date to resolve (see parseDocDate) and
// abs(now.Sub(fieldTime)) <= duration. This is the only terminal check
// that actually reads now.
//
// within is always evaluated against the full resolved instant, never
// truncated to a calendar day, even for a date-only literal — it's
// inherently about elapsed wall-clock duration.
func compileWithin(want any, negate bool) func(val gjson.Result, now time.Time) bool {
	w, ok := want.(WithinValue)
	if !ok {
		return alwaysFalseNow
	}
	return func(val gjson.Result, now time.Time) bool {
		docVal, ok := parseDocDate(val)
		if !ok {
			return negate
		}
		within := isWithin(docVal.Time, now, w.Duration)
		return within != negate
	}
}

// isWithin reports whether t lies within d of now, in either direction.
//
// It compares instants instead of taking now.Sub(t), which saturates for an instant more than ~292 years away:
// negating the saturated minimum duration stays negative, so a far-away instant would be reported as within.
func isWithin(t, now time.Time, d time.Duration) bool {
	return !t.Before(now.Add(-d)) && !t.After(now.Add(d))
}

// alwaysFalseNow is the now-aware counterpart of explain.go's alwaysFalse,
// used to fail closed on an unexpected operand type.
func alwaysFalseNow(_ gjson.Result, _ time.Time) bool { return false }

// compileIncludes compiles "includes" (negate=false) or "not_includes"
// (negate=true) against want, specializing the per-element equality check
// once on want's concrete type.
//
// val must be a genuine JSON array; gjson's val.Array() on a non-array
// otherwise returns a one-element slice wrapping the result itself, which
// would incorrectly let "includes" succeed against a scalar or object.
func compileIncludes(want any, negate bool) func(val gjson.Result, now time.Time) bool {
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
		elemEq = func(gjson.Result) bool { return false }
	}
	return func(val gjson.Result, _ time.Time) bool {
		if !val.Exists() || !val.IsArray() {
			return false
		}
		found := existsInArrayElem(val, elemEq)
		return found != negate
	}
}

// existsInArrayElem is existsInArray's per-element-only counterpart, for
// checks that never need the current time (every compileIncludes element
// equality check). Kept separate so the array scan doesn't thread an
// unused now parameter through.
func existsInArrayElem(arr gjson.Result, check func(val gjson.Result) bool) bool {
	found := false
	arr.ForEach(func(_, value gjson.Result) bool {
		if check(value) {
			found = true
			return false
		}
		return true
	})
	return found
}

// compileStringPattern compiles the starts/ends/contains family (and their
// negations) against a string operand using the given matchFn
// (strings.HasPrefix, strings.HasSuffix, or strings.Contains). A non-string
// want is unreachable for filters produced by Parse (parseStringValue only
// accepts STRING tokens), but is handled by failing closed.
func compileStringPattern(matchFn func(s, substr string) bool, want any, negate bool) func(val gjson.Result) bool {
	w, isStr := want.(string)
	if !isStr {
		return func(gjson.Result) bool { return false }
	}
	return func(val gjson.Result) bool {
		if val.Type != gjson.String {
			return false
		}
		return matchFn(val.Str, w) != negate
	}
}
