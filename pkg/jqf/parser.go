package jqf

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// parser holds the token stream and the current read position. src, the
// original expression string, is kept only so error messages can show a
// caret under the offending position; it's optional, falling back to a
// bare byte offset when omitted.
type parser struct {
	tokens []token
	pos    int
	src    string
}

// newParser builds a parser over tokens. src, if provided, is the original
// expression string those tokens were scanned from, used for error
// messages with a source snippet and caret.
func newParser(tokens []token, src ...string) *parser {
	p := &parser{tokens: tokens}
	if len(src) > 0 {
		p.src = src[0]
	}
	return p
}

// errAt builds a human-friendly error for a problem at rune offset pos,
// using a source snippet with a caret when src is available, or a plain
// "at position N" phrase otherwise.
func (p *parser) errAt(pos int, format string, args ...any) error {
	if p.src == "" {
		msg := fmt.Sprintf(format, args...)
		return fmt.Errorf("%s (at position %d)", msg, pos)
	}
	return syntaxError(p.src, pos, format, args...)
}

// peek returns the token at the current position without advancing.
// Returns a synthetic tokenEOF if the position is past the end of the slice.
func (p *parser) peek() token {
	if p.pos >= len(p.tokens) {
		return token{typ: tokenEOF}
	}
	return p.tokens[p.pos]
}

func (p *parser) advance() token {
	t := p.tokens[p.pos]
	p.pos++
	return t
}

// expect consumes and returns the next token if its type matches tt.
// Returns an error if the types differ, leaving the position unchanged.
func (p *parser) expect(tt tokenType) (token, error) {
	t := p.peek()
	if t.typ != tt {
		return token{}, p.errAt(t.pos, "expected %s here, but found %s instead", describeTokenType(tt), describeToken(t))
	}
	return p.advance(), nil
}

// parse is the top-level entry point. It parses a complete filter expression
// and verifies there are no leftover tokens after the expression.
func (p *parser) parse() (*Group, error) {
	group, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if p.peek().typ != tokenEOF {
		t := p.peek()
		return nil, p.errAt(t.pos, "the expression should have ended here, but it continues with %s", describeToken(t))
	}
	return group, nil
}

// parseExpr parses a flat chain of conditions/groups joined by AND or OR.
// Mixing AND and OR at the same level without parentheses is a parse
// error; the caller must use explicit parentheses, e.g. (a OR b) AND c.
func (p *parser) parseExpr() (*Group, error) {
	first, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}

	tt := p.peek().typ
	if tt != tokenAnd && tt != tokenOr {
		return first, nil
	}

	var logic string
	if tt == tokenAnd {
		logic = "AND"
	} else {
		logic = "OR"
	}

	group := Group{Logic: logic}
	group = mergeInto(group, *first)

	for {
		tt = p.peek().typ
		if tt != tokenAnd && tt != tokenOr {
			break
		}
		var nextLogic string
		if tt == tokenAnd {
			nextLogic = "AND"
		} else {
			nextLogic = "OR"
		}
		if nextLogic != logic {
			t := p.peek()
			return nil, p.errAt(t.pos,
				"cannot mix AND and OR at the same level — found %s where %s was expected; "+
					"wrap one side in parentheses to make the grouping explicit, e.g. (a AND b) OR c",
				nextLogic, logic,
			)
		}
		p.advance() // consume the connective
		right, err := p.parsePrimary()
		if err != nil {
			return nil, err
		}
		group = mergeInto(group, *right)
	}

	return &group, nil
}

// mergeInto adds child into parent, flattening when safe: a child with the
// same logic hands over its conditions and sub-groups directly; a bare
// single-condition AND wrapper is unwrapped; otherwise child is nested as a
// sub-group. This keeps the tree as shallow as possible while preserving
// operator precedence.
func mergeInto(parent Group, child Group) Group {
	if child.Logic == parent.Logic {
		parent.Conditions = append(parent.Conditions, child.Conditions...)
		parent.Groups = append(parent.Groups, child.Groups...)
		return parent
	}
	if child.Logic == "AND" && len(child.Conditions) == 1 && len(child.Groups) == 0 {
		parent.Conditions = append(parent.Conditions, child.Conditions...)
		return parent
	}
	parent.Groups = append(parent.Groups, child)
	return parent
}

// parsePrimary implements the grammar rule:
//
//	primary = "(" expr ")" | condition
func (p *parser) parsePrimary() (*Group, error) {
	if p.peek().typ == tokenLParen {
		p.advance()
		group, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tokenRParen); err != nil {
			return nil, err
		}
		return group, nil
	}

	cond, err := p.parseCondition()
	if err != nil {
		return nil, err
	}
	return &Group{Logic: "AND", Conditions: []Condition{cond}}, nil
}

// parseCondition parses a single condition: path, operator, optional value.
// "not" may precede present, includes, starts, ends, or contains; using it
// before any other operator is a parse error.
func (p *parser) parseCondition() (Condition, error) {
	pathPos := p.peek().pos
	path, err := p.parsePath()
	if err != nil {
		return Condition{}, err
	}

	if path[len(path)-1].FanOut {
		return Condition{}, p.errAt(p.peek().pos,
			"a fan-out (\"[]\") needs a field after it to say what to check on each element — "+
				"e.g. orders[].price, not a bare orders[] followed by an operator")
	}

	negated := false
	if p.peek().typ == tokenNot {
		negated = true
		p.advance()
		switch p.peek().typ {
		case tokenPresent, tokenIncludes, tokenStarts, tokenEnds, tokenContains, tokenWithin:
		default:
			t := p.peek()
			if t.typ == tokenIdent && isMetric(t.val) {
				return Condition{}, p.errAt(t.pos,
					"\"not\" can't be used with %s — to find the vectors that are not close, use a lower limit, like %s(>= 0.3)", t.val, t.val)
			}
			return Condition{}, p.errAt(t.pos,
				"\"not\" may only precede present, includes, starts, ends, contains, or within — found %s instead",
				describeToken(t),
			)
		}
	}

	switch p.peek().typ {
	case tokenPresent:
		p.advance()
		op := "present"
		if negated {
			op = "not_present"
		}
		return Condition{Path: path, Operator: op}, nil

	case tokenIncludes:
		p.advance()
		val, err := p.parseValue()
		if err != nil {
			return Condition{}, err
		}
		op := "includes"
		if negated {
			op = "not_includes"
		}
		return Condition{Path: path, Operator: op, Value: val}, nil

	case tokenStarts:
		p.advance()
		val, err := p.parseStringValue()
		if err != nil {
			return Condition{}, err
		}
		op := "starts"
		if negated {
			op = "not_starts"
		}
		return Condition{Path: path, Operator: op, Value: val}, nil

	case tokenEnds:
		p.advance()
		val, err := p.parseStringValue()
		if err != nil {
			return Condition{}, err
		}
		op := "ends"
		if negated {
			op = "not_ends"
		}
		return Condition{Path: path, Operator: op, Value: val}, nil

	case tokenContains:
		p.advance()
		val, err := p.parseStringValue()
		if err != nil {
			return Condition{}, err
		}
		op := "contains"
		if negated {
			op = "not_contains"
		}
		return Condition{Path: path, Operator: op, Value: val}, nil

	case tokenWithin:
		p.advance()
		val, err := p.parseWithinValue()
		if err != nil {
			return Condition{}, err
		}
		op := "within"
		if negated {
			op = "not_within"
		}
		return Condition{Path: path, Operator: op, Value: val}, nil

	case tokenEq, tokenNeq, tokenGt, tokenLt, tokenGte, tokenLte:
		opTok := p.advance()
		op := opTok.val
		val, err := p.parseValue()
		if err != nil {
			return Condition{}, err
		}
		// Ordering operators are only meaningful for numbers and dates.
		switch op {
		case ">", "<", ">=", "<=":
			switch val.(type) {
			case bool:
				return Condition{}, p.errAt(opTok.pos,
					"%s doesn't make sense for a true/false value — true/false can only be compared with = or !=", op)
			case string:
				return Condition{}, p.errAt(opTok.pos,
					"%s doesn't make sense for a string value — strings can only be compared with = or !=, "+
						"ordering works for numbers and dates", op)
			}
		}
		return Condition{Path: path, Operator: op, Value: val}, nil

	default:
		t := p.peek()
		if t.typ == tokenIdent && isMetric(t.val) {
			return p.parseVector(path, pathPos)
		}
		if p.pos > 0 && p.tokens[p.pos-1].typ == tokenNot {
			return Condition{}, p.errAt(t.pos,
				"expected an operator after the field \"not\", but found %s — to negate a condition, write \"not\" after the field path, like name not present",
				describeToken(t))
		}
		return Condition{}, p.errAt(t.pos,
			"expected an operator (such as =, >, present, includes, starts, ends, contains, within, cosine, or euclidean) after the field path, but found %s",
			describeToken(t))
	}
}

// parsePath parses a path expression:
//
//	path = segment { "." segment | "[]" | "[" integer "]" }
//
// The first segment must be a named field (identifier or quoted string); the
// path cannot start with an index or fan-out.
func (p *parser) parsePath() ([]PathSegment, error) {
	var segments []PathSegment

	seg, err := p.parseSegment()
	if err != nil {
		return nil, err
	}
	segments = append(segments, seg)

	for {
		switch p.peek().typ {
		case tokenDot:
			p.advance()
			seg, err := p.parseSegment()
			if err != nil {
				return nil, err
			}
			segments = append(segments, seg)

		case tokenFanOut:
			p.advance()
			segments = append(segments, PathSegment{FanOut: true})
			// parseSegment enforces the field name itself on the next loop.
			if p.peek().typ != tokenDot {
				t := p.peek()
				return nil, p.errAt(t.pos,
					"a fan-out (\"[]\") must be followed by \".field\" to say what to check on each element, but found %s",
					describeToken(t))
			}

		case tokenLBracket:
			p.advance()
			numTok, err := p.expect(tokenNumber)
			if err != nil {
				t := p.peek()
				return nil, p.errAt(t.pos, "expected integer index between the brackets, like [0], but found %s", describeToken(t))
			}
			// The grammar requires a plain digit run: no sign (not even "-0") and no decimal point.
			// Parsed as an integer, not a float64, which can't hold every int exactly.
			idx, err := strconv.Atoi(numTok.val)
			if err != nil || strings.HasPrefix(numTok.val, "-") || strings.ContainsRune(numTok.val, '.') {
				return nil, p.errAt(numTok.pos,
					"array index must be a non-negative integer, like [0] or [3] — %q isn't one", numTok.val)
			}
			if _, err := p.expect(tokenRBracket); err != nil {
				return nil, err
			}
			segments = append(segments, PathSegment{Index: &idx})

		default:
			return segments, nil
		}
	}
}

// parseSegment parses a single named-field segment: an unquoted identifier or a
// double-quoted string. Quoted strings allow field names that contain dots,
// spaces, or other characters not valid in identifiers.
//
// A keyword is a name here as well, as no other one can start or continue a
// path. Only AND and OR stay reserved.
func (p *parser) parseSegment() (PathSegment, error) {
	t := p.peek()
	switch t.typ {
	case tokenIdent, tokenNot, tokenPresent, tokenIncludes, tokenStarts, tokenEnds, tokenContains,
		tokenTrue, tokenFalse, tokenWithin, tokenHours, tokenMinutes, tokenSeconds:
		p.advance()
		return PathSegment{Key: t.val}, nil
	case tokenAnd, tokenOr:
		return PathSegment{}, p.errAt(t.pos,
			"expected a field name here, but found %s — a field with this name needs quotes, like \"%s\"", describeToken(t), t.val)
	case tokenString:
		p.advance()
		return PathSegment{Key: t.val}, nil
	default:
		return PathSegment{}, p.errAt(t.pos,
			"expected a field name here (a plain word like age, or a quoted name like \"field name\"), but found %s",
			describeToken(t))
	}
}

// parseValue parses a right-hand-side value for comparison and membership
// operators: quoted string, number, true, false, or an unquoted date
// literal.
func (p *parser) parseValue() (any, error) {
	t := p.peek()
	switch t.typ {
	case tokenString:
		p.advance()
		return t.val, nil
	case tokenNumber:
		p.advance()
		f, err := strconv.ParseFloat(t.val, 64)
		if err != nil {
			return nil, p.errAt(t.pos, "%q doesn't look like a valid number", t.val)
		}
		return f, nil
	case tokenDate:
		p.advance()
		dv, err := parseDateLiteral(t.val)
		if err != nil {
			return nil, p.errAt(t.pos, "%s", err.Error())
		}
		return dv, nil
	case tokenTrue:
		p.advance()
		return true, nil
	case tokenFalse:
		p.advance()
		return false, nil
	default:
		return nil, p.errAt(t.pos,
			"expected value here: a quoted string, a number, a date, or true/false — but found %s",
			describeToken(t))
	}
}

// parseStringValue parses a right-hand-side value for starts/ends/contains:
// only a double-quoted string is accepted.
func (p *parser) parseStringValue() (string, error) {
	t := p.peek()
	if t.typ != tokenString {
		return "", p.errAt(t.pos,
			"expected a quoted string here — starts/ends/contains require a quoted string, but found %s",
			describeToken(t))
	}
	p.advance()
	return t.val, nil
}

// parseWithinValue parses a `within` / `not within` right-hand side: a
// non-negative number followed by hours/minutes/seconds, e.g. "24 hours".
//
// The magnitude is bounded above so it can't overflow time.Duration's
// int64-nanosecond range — an overflow would silently wrap to a negative
// Duration, making the filter match nothing instead of erroring.
func (p *parser) parseWithinValue() (WithinValue, error) {
	numTok := p.peek()
	if numTok.typ != tokenNumber {
		return WithinValue{}, p.errAt(numTok.pos,
			"expected a number here — within/not within requires a number followed by hours, minutes, or seconds, but found %s",
			describeToken(numTok))
	}
	p.advance()
	n, err := strconv.ParseFloat(numTok.val, 64)
	if err != nil {
		return WithinValue{}, p.errAt(numTok.pos, "%q doesn't look like a valid number", numTok.val)
	}
	if n < 0 {
		return WithinValue{}, p.errAt(numTok.pos,
			"within/not within requires a non-negative number — %q is negative, but a duration can't be", numTok.val)
	}

	unitTok := p.peek()
	var unit string
	var unitDur time.Duration
	switch unitTok.typ {
	case tokenHours:
		unit = "hours"
		unitDur = time.Hour
	case tokenMinutes:
		unit = "minutes"
		unitDur = time.Minute
	case tokenSeconds:
		unit = "seconds"
		unitDur = time.Second
	default:
		return WithinValue{}, p.errAt(unitTok.pos,
			"expected a time unit here — within/not within requires hours, minutes, or seconds, but found %s",
			describeToken(unitTok))
	}

	// maxDurationNanoseconds is exactly 2^63, one past the largest Duration, so a product equal to it
	// overflows as well, while every float64 below it converts safely
	nanos := n * float64(unitDur)
	if nanos >= maxDurationNanoseconds {
		maxMagnitude := maxDurationNanoseconds / float64(unitDur)
		return WithinValue{}, p.errAt(numTok.pos,
			"%q %s is too large a duration to represent — the largest supported duration is about %s %s (~292 years)",
			numTok.val, unit, strconv.FormatFloat(maxMagnitude, 'f', 0, 64), unit)
	}
	p.advance()

	// rounded, not truncated: 2.01 seconds is 2009999999.9999998 as a float64
	dur := time.Duration(math.Round(nanos))
	return WithinValue{Duration: dur, Unit: unit}, nil
}

// maxDurationNanoseconds is the ceiling (in nanoseconds) of a time.Duration as a float64:
// float64(math.MaxInt64) rounds up to 2^63, one past the largest Duration, so it is exclusive.
var maxDurationNanoseconds = float64(math.MaxInt64)
