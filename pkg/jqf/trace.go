package jqf

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Trace is one node in an explanation tree produced by ApplyExplain. It
// records a single filter-evaluation step — a condition check, an AND/OR
// group, or the document root — together with its outcome and (for failed
// leaf checks) the expected/actual values that explain the failure.
//
// Trace is only populated when explain mode is used; Apply does not
// allocate or populate any Trace values.
//
// A Trace can be rendered, together with other documents' Traces, via [RenderTracesHTML].
type Trace struct {
	// Label describes this node: "AND" or "OR" for a group node, or
	// "Filter: <condition>" (using [Condition.String]'s rendering) for a
	// leaf condition node.
	Label string

	// Pass reports whether this node's check succeeded. For group nodes it
	// reports the group's combined result, not just its first child.
	Pass bool

	// Props holds flat annotations rendered as bullet points under this
	// node: "PASS"/"FAIL" plus, for a failed leaf with a comparable
	// expected/actual pair, "Expected: ..." and "Actual: ..." lines.
	Props []string

	// Children holds nested evaluation steps: a group's member
	// conditions/sub-groups, in evaluation order. Leaf condition nodes have
	// no children.
	Children []Trace
}

func (t *Trace) addChild(child Trace) {
	t.Children = append(t.Children, child)
}

// withExpectedActual appends "Expected: <verb> <expected>" / "Actual: ..." property lines
// to t, applying shortenDiff's long-string shortening rules to the expected and actual values,
// so the first difference is found between the values and not shifted by the verb.
func (t *Trace) withExpectedActual(verb, expected, actual string) *Trace {
	expected, actual = escapeColors(expected), escapeColors(actual)

	expShown, actShown := shortenDiffPair(expected, actual)
	if expShown != "" {
		verb += " " + expShown
	}
	t.Props = append(t.Props,
		"Expected: "+verb,
		"Actual: "+actShown,
	)
	return t
}

// escapeColors shows an escape character as text. Inside a value it is data, and never the coloring of a difference.
func escapeColors(value string) string {
	return strings.ReplaceAll(value, "\x1b", `\x1b`)
}

// --- Long string diff shortening -----------------------------------------

// diffShortenThreshold is the string length above which shortenDiffPair
// shows only the region around the first differing rune instead of the
// full value.
const diffShortenThreshold = 20

// ansiGreen and ansiRed bracket the differing rune in shortened
// expected/actual strings (green in expected, red in actual).
const (
	ansiGreen = "\x1b[32m"
	ansiRed   = "\x1b[31m"
	ansiReset = "\x1b[0m"
)

var ansiColors = strings.NewReplacer(ansiGreen, "", ansiRed, "", ansiReset, "")

// StripColors removes the colors that mark differences in a Trace's props, for clients that are not terminals
func StripColors(prop string) string {
	return ansiColors.Replace(prop)
}

// shortenDiffPair renders expected/actual for display in a Trace's
// Expected/Actual property lines.
//
// If either string is at most diffShortenThreshold runes, both are
// returned unchanged. Otherwise both are shortened to a small window
// around the first differing rune, colored (green in expected, red in
// actual), with the byte offset of the difference appended, e.g.:
//
//	Expected: ...999a999... (at byte 61)
//	Actual:   ...999b999... (at byte 61)
func shortenDiffPair(expected, actual string) (string, string) {
	if utf8.RuneCountInString(expected) <= diffShortenThreshold || utf8.RuneCountInString(actual) <= diffShortenThreshold {
		return expected, actual
	}

	expRunes := []rune(expected)
	actRunes := []rune(actual)

	diffIdx, ok := firstDiffIndex(expRunes, actRunes)
	if !ok {
		// Identical strings, or one is a pure prefix of the other — fall
		// back to showing both untouched rather than highlighting nothing.
		return expected, actual
	}

	expShown := shortenAround(expRunes, diffIdx, ansiGreen)
	actShown := shortenAround(actRunes, diffIdx, ansiRed)

	// Byte offset of the difference, computed against the original string
	// (not the rune slice), since "position" is most useful to a reader
	// correlating against raw JSON/source bytes.
	pos := len(string(expRunes[:diffIdx]))
	suffix := fmt.Sprintf(" (at position %s)", strconv.Itoa(pos))

	return expShown + suffix, actShown + suffix
}

// firstDiffIndex returns the index of the first rune at which a and b
// differ. ok is false if one is a prefix of the other (no differing rune
// exists within the shorter length) or they are identical.
func firstDiffIndex(a, b []rune) (int, bool) {
	n := min(len(b), len(a))
	for i := range n {
		if a[i] != b[i] {
			return i, true
		}
	}
	return 0, false
}

// shortenAround returns a window of diffContext runes on either side of
// runes[diffIdx], with that rune itself wrapped in the given ANSI color
// code, and "..." ellipses prepended/appended whenever runes were omitted
// on that side.
func shortenAround(runes []rune, diffIdx int, color string) string {
	// diffContext is the number of runes of context kept on each side of the
	// first difference when shortening a long expected/actual string pair.
	const diffContext = 3
	start := diffIdx - diffContext
	leadingEllipsis := start > 0
	if start < 0 {
		start = 0
	}
	end := diffIdx + diffContext + 1 // +1 to include the differing rune itself
	trailingEllipsis := end < len(runes)
	if end > len(runes) {
		end = len(runes)
	}

	var sb strings.Builder
	if leadingEllipsis {
		sb.WriteString("...")
	}
	sb.WriteString(string(runes[start:diffIdx]))
	sb.WriteString(color)
	sb.WriteRune(runes[diffIdx])
	sb.WriteString(ansiReset)
	if diffIdx+1 < end {
		sb.WriteString(string(runes[diffIdx+1 : end]))
	}
	if trailingEllipsis {
		sb.WriteString("...")
	}
	return sb.String()
}

// stripANSI removes the ansiGreen/ansiRed/ansiReset sequences (used by
// shortenAround) from s, for contexts that need plain text — e.g. a
// failure reason that will itself be HTML-escaped rather than rendered
// through ansiToHTML's span-based coloring.
func stripANSI(s string) string {
	s = strings.ReplaceAll(s, ansiGreen, "")
	s = strings.ReplaceAll(s, ansiRed, "")
	s = strings.ReplaceAll(s, ansiReset, "")
	return s
}

// formatValue renders an arbitrary condition operand (string, float64,
// bool, or nil) as a display string for Expected/Actual property lines.
// Strings are shown unquoted (quoting adds visual noise once they're
// already labeled "Expected:"/"Actual:"); other types use their natural
// formatting.
func formatValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return "<missing>"
	default:
		return fmt.Sprintf("%v", x)
	}
}
