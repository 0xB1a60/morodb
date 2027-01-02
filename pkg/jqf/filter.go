package jqf

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// PathSegment represents a single step in a field path. Exactly one field
// is meaningful per segment: Key for a named field, Index for an [n]
// access, FanOut for a [] fan-out.
type PathSegment struct {
	Key    string // field name for a named-field segment
	Index  *int   // element index for an [n] segment; nil for all other kinds
	FanOut bool   // true for a [] fan-out segment
}

// String renders the segment: "[]" for fan-out, "[n]" for index, or the
// field name.
func (s PathSegment) String() string {
	if s.FanOut {
		return "[]"
	}
	if s.Index != nil {
		return fmt.Sprintf("[%d]", *s.Index)
	}
	return s.Key
}

// DateValue is the parsed form of an unquoted date/datetime literal, used
// as a Condition.Value for comparison operators when the right-hand side
// is a date.
//
// Time holds the parsed instant (UTC if the literal had no explicit
// timezone offset). DateOnly is true when the literal had no time-of-day
// component; comparisons against a date-only value ignore the time-of-day
// on both sides — see compileDateComparison in compile.go.
type DateValue struct {
	Time     time.Time
	DateOnly bool
}

// WithinValue is the parsed form of a `within` / `not within` right-hand
// side (e.g. "within 24 hours"). Unit is kept only for display; the
// comparison itself only needs Duration.
type WithinValue struct {
	Duration time.Duration
	Unit     string // "hours", "minutes", or "seconds" — display only
}

// dateLayouts lists the time.Parse layouts parseDateLiteral tries, most
// specific first: timezone-offset datetime, no-timezone datetime (defaults
// to UTC), then date-only. Trying timezone-aware first matters since
// "2025-01-01T12:00:00Z" could otherwise partially match the no-timezone
// layout.
var dateLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02",
}

// dateShape is the exact DATE grammar of spec §5.2. time.Parse alone is more lenient: it takes a one-digit
// hour and an offset of +24:00 or +23:60, so the shape is checked first and the offset's range below.
var dateShape = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}(?:T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-](\d{2}):(\d{2}))?)?$`)

// parseDateLiteral parses raw (the exact text of a tokenDate token) into a
// DateValue, trying each of dateLayouts in turn. DateOnly is set when only
// the shortest (date-only) layout matched.
func parseDateLiteral(raw string) (DateValue, error) {
	invalid := fmt.Errorf(
		"%q isn't a valid date — expected one of: %s (e.g. 2025-01-01T12:00:00), "+
			"%s (e.g. 2025-01-01T12:00:00Z or 2025-01-01T12:00:00+02:00), or %s (e.g. 2025-01-01)",
		raw, dateLayouts[1], dateLayouts[0], dateLayouts[2])

	shape := dateShape.FindStringSubmatch(raw)
	if shape == nil {
		return DateValue{}, invalid
	}
	if shape[1] != "" && (shape[1] > "23" || shape[2] > "59") {
		return DateValue{}, invalid
	}

	for i, layout := range dateLayouts {
		t, err := time.Parse(layout, raw)
		if err != nil {
			continue
		}
		return DateValue{Time: t, DateOnly: i == len(dateLayouts)-1}, nil
	}
	return DateValue{}, invalid
}

// Condition is a single predicate in a filter expression. Value holds the
// right-hand operand (string, float64, bool, DateValue, WithinValue,
// VectorValue, or nil for present/not_present).
type Condition struct {
	Path     []PathSegment
	Operator string
	Value    any
}

// negatedDisplay maps each negated operator to its display form.
var negatedDisplay = map[string]string{
	"not_present":  "not present",
	"not_includes": "not includes",
	"not_starts":   "not starts",
	"not_ends":     "not ends",
	"not_contains": "not contains",
	"not_within":   "not within",
}

// String returns a compact representation, e.g. `age > 30`, `name = "Alice"`,
// `x not present`, `created_at within 24 hours`.
func (c Condition) String() string {
	path := pathSegmentsToString(c.Path)
	opDisplay := c.Operator
	if d, ok := negatedDisplay[c.Operator]; ok {
		opDisplay = d
	}
	if c.Value == nil {
		return fmt.Sprintf("%s %s", path, opDisplay)
	}
	switch v := c.Value.(type) {
	case string:
		return fmt.Sprintf("%s %s %q", path, opDisplay, v)
	case DateValue:
		return fmt.Sprintf("%s %s %s", path, opDisplay, v.String())
	case WithinValue:
		return fmt.Sprintf("%s %s %s", path, opDisplay, v.String())
	case VectorValue:
		return path + " " + opDisplay + v.String()
	default:
		return fmt.Sprintf("%s %s %v", path, opDisplay, v)
	}
}

// String renders a DateValue as it would appear in source.
func (d DateValue) String() string {
	if d.DateOnly {
		return d.Time.Format("2006-01-02")
	}
	if d.Time.Nanosecond() != 0 {
		return d.Time.Format("2006-01-02T15:04:05.999999999Z07:00")
	}
	return d.Time.Format("2006-01-02T15:04:05Z07:00")
}

// String renders a WithinValue as "<N> <unit>", e.g. "24 hours".
func (w WithinValue) String() string {
	var n float64
	switch w.Unit {
	case "hours":
		n = w.Duration.Hours()
	case "minutes":
		n = w.Duration.Minutes()
	case "seconds":
		n = w.Duration.Seconds()
	}
	return fmt.Sprintf("%s %s", strconv.FormatFloat(n, 'g', -1, 64), w.Unit)
}

// FormatPath renders a path for a message. Two different paths can have the same text.
func FormatPath(path []PathSegment) string {
	return pathSegmentsToString(path)
}

// pathSegmentsToString renders a path as a dot-separated string, for
// display only. For stable keying use pathKey in validate.go instead.
func pathSegmentsToString(segs []PathSegment) string {
	var out strings.Builder
	for i, seg := range segs {
		switch {
		case seg.FanOut:
			out.WriteString("[]")
		case seg.Index != nil:
			fmt.Fprintf(&out, "[%d]", *seg.Index)
		default:
			if i > 0 {
				out.WriteString(".")
			}
			out.WriteString(seg.Key)
		}
	}
	return out.String()
}

// Group is a logical grouping of conditions and nested sub-groups. Logic is
// always "AND" or "OR". The parser flattens consecutive same-logic chains,
// so `a=1 AND b=2 AND c=3` produces one AND group with three conditions
// rather than a nested binary tree.
type Group struct {
	Logic      string
	Conditions []Condition
	Groups     []Group
}

// Filter is the result of successfully parsing and validating a filter expression.
type Filter struct {
	Raw  string
	Root Group
}
