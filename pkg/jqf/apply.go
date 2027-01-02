package jqf

import (
	"time"

	"github.com/tidwall/gjson"
)

// EvalContext carries the per-evaluation inputs a [CompiledFilter] needs
// beyond the document itself. Nothing in this package calls time.Now()
// internally, so evaluation is fully deterministic: the caller supplies Now
// to [CompiledFilter.Apply] and [CompiledFilter.ApplyExplain].
type EvalContext struct {
	// Now is the "current time" used by `within`/`not within` conditions.
	Now time.Time

	// Vectors has the vectors of the document, used by `cosine` and
	// `euclidean` conditions. Without it, none of those match.
	Vectors Vectors
}

// CompiledFilter wraps a parsed [Filter] so it can be evaluated against JSON
// documents repeatedly without re-parsing the expression each time.
//
// Compile does all of the work that depends only on the filter expression
// itself — AND/OR evaluation order, operator/operand-type resolution, gjson
// path strings, fan-out handling — exactly once, up front, producing a
// closure tree (see compile.go). Apply just parses the document and invokes
// that closure.
//
// CompiledFilter also retains the parsed [Filter] itself, so
// [CompiledFilter.ApplyExplain] can walk it directly, recording a [Trace] —
// a separate tree-walker (see explain.go) that Apply never touches.
type CompiledFilter struct {
	match  matcher
	filter Filter
}

// Compile wraps f for repeated evaluation via Apply, and via
// [CompiledFilter.ApplyExplain]. f must not be nil.
func Compile(f Filter) CompiledFilter {
	return CompiledFilter{
		filter: f,
		match:  compileFilter(f),
	}
}

// Apply reports whether root matches the compiled filter, with ctx as
// the input of the conditions that need more than the document.
//
// # Fan-out semantics
//
// For a "[]" path segment: positive operators (=, >, present, includes,
// starts, ...) match if ANY element produced by expanding the fan-out
// satisfies the rest of the condition. Negated operators (not_present,
// not_includes, ...) are the logical negation of that — "not_X" is true iff
// no element satisfies "X" — which differs from "any element fails X"
// whenever results are mixed across elements. A fan-out over an
// empty/missing/non-array collection makes every positive condition false
// and every negated condition true. Multiple fan-outs in one path compose
// over the full cross-product.
func (cf *CompiledFilter) Apply(root gjson.Result, ctx EvalContext) bool {
	return cf.match(root, ctx)
}

// ApplyExplain evaluates root against the filter exactly as Apply does, but
// additionally returns a [Trace] recording every condition and group
// evaluated, including expected/actual values for failed leaf checks. The
// boolean result matches what Apply(root) would return.
//
// The returned Trace can be rendered, together with other documents' Traces,
// via [RenderTracesHTML]; see html.go.
func (cf *CompiledFilter) ApplyExplain(root gjson.Result, ctx EvalContext) (bool, Trace) {
	return explainGroup(cf.filter.Root, root, ctx)
}
