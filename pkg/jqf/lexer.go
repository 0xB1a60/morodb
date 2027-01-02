package jqf

import (
	"fmt"
	"strings"
	"unicode"
)

type tokenType int

const (
	tokenIdent    tokenType = iota // unquoted identifier
	tokenString                    // double-quoted string literal
	tokenNumber                    // numeric literal
	tokenDate                      // unquoted date/datetime literal
	tokenDot                       // '.'
	tokenLBracket                  // '['
	tokenRBracket                  // ']'
	tokenFanOut                    // '[]'
	tokenEq                        // '='
	tokenNeq                       // '!='
	tokenGt                        // '>'
	tokenLt                        // '<'
	tokenGte                       // '>='
	tokenLte                       // '<='
	tokenAnd                       // keyword AND
	tokenOr                        // keyword OR
	tokenNot                       // keyword not
	tokenPresent                   // keyword present
	tokenIncludes                  // keyword includes
	tokenStarts                    // keyword starts
	tokenEnds                      // keyword ends
	tokenContains                  // keyword contains
	tokenTrue                      // keyword true
	tokenFalse                     // keyword false
	tokenWithin                    // keyword within
	tokenHours                     // keyword hours
	tokenMinutes                   // keyword minutes
	tokenSeconds                   // keyword seconds
	tokenLParen                    // '('
	tokenRParen                    // ')'
	tokenComma                     // ','
	tokenEOF                       // synthetic end-of-input sentinel
)

// tokenNames maps each tokenType to its display string for error messages.
var tokenNames = map[tokenType]string{
	tokenIdent:    "IDENT",
	tokenString:   "STRING",
	tokenNumber:   "NUMBER",
	tokenDate:     "DATE",
	tokenDot:      ".",
	tokenLBracket: "[",
	tokenRBracket: "]",
	tokenFanOut:   "[]",
	tokenEq:       "=",
	tokenNeq:      "!=",
	tokenGt:       ">",
	tokenLt:       "<",
	tokenGte:      ">=",
	tokenLte:      "<=",
	tokenAnd:      "AND",
	tokenOr:       "OR",
	tokenNot:      "not",
	tokenPresent:  "present",
	tokenIncludes: "includes",
	tokenStarts:   "starts",
	tokenEnds:     "ends",
	tokenContains: "contains",
	tokenTrue:     "true",
	tokenFalse:    "false",
	tokenWithin:   "within",
	tokenHours:    "hours",
	tokenMinutes:  "minutes",
	tokenSeconds:  "seconds",
	tokenLParen:   "(",
	tokenRParen:   ")",
	tokenComma:    ",",
	tokenEOF:      "EOF",
}

// String returns the display name for the token type, falling back to a
// numeric form for unknown values.
func (t tokenType) String() string {
	if s, ok := tokenNames[t]; ok {
		return s
	}
	return fmt.Sprintf("tokenType(%d)", int(t))
}

type token struct {
	typ tokenType
	val string
	pos int // rune offset of the first character of this token in the input
}

type lexer struct {
	src   string // the original input string, kept only for error messages
	input []rune // full input decoded to runes for correct Unicode handling
	pos   int    // current read position (index into input)
}

func newLexer(input string) *lexer {
	return &lexer{src: input, input: []rune(input)}
}

// peek returns the rune at the current position without advancing.
// Returns (0, false) at end of input.
func (l *lexer) peek() (rune, bool) {
	if l.pos >= len(l.input) {
		return 0, false
	}
	return l.input[l.pos], true
}

// peekAt returns the rune at position (current + offset) without advancing.
// Returns (0, false) if the position is past the end of input.
func (l *lexer) peekAt(offset int) (rune, bool) {
	idx := l.pos + offset
	if idx >= len(l.input) {
		return 0, false
	}
	return l.input[idx], true
}

// advance consumes and returns the rune at the current position.
// Callers must not call advance when at end of input.
func (l *lexer) advance() rune {
	ch := l.input[l.pos]
	l.pos++
	return ch
}

func (l *lexer) skipWhitespace() {
	for {
		ch, ok := l.peek()
		if !ok || !unicode.IsSpace(ch) {
			break
		}
		l.advance()
	}
}

// readString scans a double-quoted string starting at the current position
// (the opening '"' not yet consumed). '\"' becomes '"'; any other '\X' is
// kept verbatim. Unterminated strings and a trailing backslash are errors.
func (l *lexer) readString() (string, error) {
	startPos := l.pos
	l.advance() // consume opening '"'
	var sb strings.Builder
	for {
		ch, ok := l.peek()
		if !ok {
			return "", syntaxError(l.src, startPos,
				"this quoted string is missing its closing \" — every \" needs a matching \" to end it")
		}
		if ch == '\\' {
			l.advance()
			next, ok := l.peek()
			if !ok {
				return "", syntaxError(l.src, l.pos,
					"this string ends right after a backslash (\\) with nothing escaped — "+
						"either close the string with \" or escape it as \\\"")
			}
			if next == '"' {
				sb.WriteRune('"')
				l.advance()
			} else {
				// Pass the backslash and the following character through unchanged.
				sb.WriteRune('\\')
				sb.WriteRune(l.advance())
			}
			continue
		}
		if ch == '"' {
			l.advance() // consume closing '"'
			return sb.String(), nil
		}
		sb.WriteRune(l.advance())
	}
}

// readNumber scans a numeric literal: [ '-' ] digit+ [ '.' digit+ ]
// [ ( 'e' | 'E' ) [ '+' | '-' ] digit+ ]. A fractional part is consumed only
// when '.' is immediately followed by a digit, so a trailing dot (e.g.
// "42.") is not swallowed, and the same goes for an exponent.
func (l *lexer) readNumber() string {
	var sb strings.Builder
	if ch, ok := l.peek(); ok && ch == '-' {
		sb.WriteRune(l.advance())
	}
	for {
		ch, ok := l.peek()
		if !ok || !unicode.IsDigit(ch) {
			break
		}
		sb.WriteRune(l.advance())
	}
	// Consume a fractional part only when '.' is immediately followed by a digit.
	if ch, ok := l.peek(); ok && ch == '.' {
		if next, ok := l.peekAt(1); ok && unicode.IsDigit(next) {
			sb.WriteRune(l.advance()) // consume '.'
			for {
				ch, ok := l.peek()
				if !ok || !unicode.IsDigit(ch) {
					break
				}
				sb.WriteRune(l.advance())
			}
		}
	}
	if ch, ok := l.peek(); ok && (ch == 'e' || ch == 'E') {
		start := 1
		if sign, ok := l.peekAt(1); ok && (sign == '+' || sign == '-') {
			start = 2
		}
		if first, ok := l.peekAt(start); ok && unicode.IsDigit(first) {
			for range start {
				sb.WriteRune(l.advance())
			}
			for {
				digit, ok := l.peek()
				if !ok || !unicode.IsDigit(digit) {
					break
				}
				sb.WriteRune(l.advance())
			}
		}
	}
	return sb.String()
}

// looksLikeDateStart reports whether input at the current position begins
// with "YYYY-MM-DD". Checked before number scanning so "2025-01-01" is
// never misread as 2025 followed by a stray "-01-01".
func (l *lexer) looksLikeDateStart() bool {
	digitsAt := func(offset, n int) bool {
		for i := range n {
			ch, ok := l.peekAt(offset + i)
			if !ok || !unicode.IsDigit(ch) {
				return false
			}
		}
		return true
	}
	runeAt := func(offset int, want rune) bool {
		ch, ok := l.peekAt(offset)
		return ok && ch == want
	}
	return digitsAt(0, 4) && runeAt(4, '-') && digitsAt(5, 2) && runeAt(7, '-') && digitsAt(8, 2)
}

// readDateLiteral scans an unquoted date/datetime literal starting at the
// current position (already confirmed via looksLikeDateStart). It greedily
// consumes digits, '-', ':', '.', 'T', 'Z', '+', leaving format validation
// to parseDateLiteral (see filter.go).
func (l *lexer) readDateLiteral() string {
	var sb strings.Builder
	for {
		ch, ok := l.peek()
		if !ok {
			break
		}
		switch {
		case unicode.IsDigit(ch), ch == '-', ch == ':', ch == '.', ch == 'T', ch == 'Z', ch == '+':
			sb.WriteRune(l.advance())
		default:
			return sb.String()
		}
	}
	return sb.String()
}

// readIdent scans an unquoted identifier starting at the current position.
// Identifiers consist of Unicode letters, decimal digits, and underscores.
func (l *lexer) readIdent() string {
	var sb strings.Builder
	for {
		ch, ok := l.peek()
		//nolint:staticcheck // original is clearer
		if !ok || !(unicode.IsLetter(ch) || unicode.IsDigit(ch) || ch == '_') {
			break
		}
		sb.WriteRune(l.advance())
	}
	return sb.String()
}

// tokenize scans the entire input and returns the resulting token slice.
// The slice always ends with a tokenEOF sentinel.
// Returns an error on any lexical problem (unexpected character, unterminated
// string, bare '!', standalone '-' without a following digit).
func (l *lexer) tokenize() ([]token, error) {
	var tokens []token

	for {
		l.skipWhitespace()
		pos := l.pos

		ch, ok := l.peek()
		if !ok {
			tokens = append(tokens, token{typ: tokenEOF, pos: pos})
			break
		}

		switch {
		case ch == '(':
			l.advance()
			tokens = append(tokens, token{typ: tokenLParen, val: "(", pos: pos})

		case ch == ')':
			l.advance()
			tokens = append(tokens, token{typ: tokenRParen, val: ")", pos: pos})

		case ch == ',':
			l.advance()
			tokens = append(tokens, token{typ: tokenComma, val: ",", pos: pos})

		case ch == '.':
			l.advance()
			tokens = append(tokens, token{typ: tokenDot, val: ".", pos: pos})

		case ch == '[':
			l.advance()
			// Disambiguate '[]' (fan-out) from '[' (opening bracket for index).
			if next, ok := l.peek(); ok && next == ']' {
				l.advance()
				tokens = append(tokens, token{typ: tokenFanOut, val: "[]", pos: pos})
			} else {
				tokens = append(tokens, token{typ: tokenLBracket, val: "[", pos: pos})
			}

		case ch == ']':
			l.advance()
			tokens = append(tokens, token{typ: tokenRBracket, val: "]", pos: pos})

		case ch == '=':
			l.advance()
			tokens = append(tokens, token{typ: tokenEq, val: "=", pos: pos})

		case ch == '!':
			// '!' is only valid as the first character of '!='.
			l.advance()
			next, ok := l.peek()
			if !ok || next != '=' {
				return nil, syntaxError(l.src, pos, "\"!\" on its own isn't a valid operator — did you mean \"!=\"?")
			}
			l.advance()
			tokens = append(tokens, token{typ: tokenNeq, val: "!=", pos: pos})

		case ch == '>':
			l.advance()
			if next, ok := l.peek(); ok && next == '=' {
				l.advance()
				tokens = append(tokens, token{typ: tokenGte, val: ">=", pos: pos})
			} else {
				tokens = append(tokens, token{typ: tokenGt, val: ">", pos: pos})
			}

		case ch == '<':
			l.advance()
			if next, ok := l.peek(); ok && next == '=' {
				l.advance()
				tokens = append(tokens, token{typ: tokenLte, val: "<=", pos: pos})
			} else {
				tokens = append(tokens, token{typ: tokenLt, val: "<", pos: pos})
			}

		case ch == '"':
			s, err := l.readString()
			if err != nil {
				return nil, err
			}
			tokens = append(tokens, token{typ: tokenString, val: s, pos: pos})

		case ch == '-' || unicode.IsDigit(ch):
			// "YYYY-MM-DD" is a date literal, not a number; '-' never
			// starts a date, so this only fires when ch is a digit.
			if ch != '-' && l.looksLikeDateStart() {
				date := l.readDateLiteral()
				tokens = append(tokens, token{typ: tokenDate, val: date, pos: pos})
				break
			}
			// A '-' is only valid here when immediately followed by a digit.
			if ch == '-' {
				next, ok := l.peekAt(1)
				if !ok || !unicode.IsDigit(next) {
					return nil, syntaxError(l.src, pos, "a \"-\" here needs to be immediately followed by a digit, to form a negative number")
				}
			}
			num := l.readNumber()
			tokens = append(tokens, token{typ: tokenNumber, val: num, pos: pos})

		case unicode.IsLetter(ch) || ch == '_':
			ident := l.readIdent()
			// Map keywords to their token types; everything else is a plain
			// identifier. Keywords are case-sensitive. All of them except AND and
			// OR are also field names, which the parser decides by their place.
			switch ident {
			case "AND":
				tokens = append(tokens, token{typ: tokenAnd, val: ident, pos: pos})
			case "OR":
				tokens = append(tokens, token{typ: tokenOr, val: ident, pos: pos})
			case "not":
				tokens = append(tokens, token{typ: tokenNot, val: ident, pos: pos})
			case "present":
				tokens = append(tokens, token{typ: tokenPresent, val: ident, pos: pos})
			case "includes":
				tokens = append(tokens, token{typ: tokenIncludes, val: ident, pos: pos})
			case "starts":
				tokens = append(tokens, token{typ: tokenStarts, val: ident, pos: pos})
			case "ends":
				tokens = append(tokens, token{typ: tokenEnds, val: ident, pos: pos})
			case "contains":
				tokens = append(tokens, token{typ: tokenContains, val: ident, pos: pos})
			case "true":
				tokens = append(tokens, token{typ: tokenTrue, val: ident, pos: pos})
			case "false":
				tokens = append(tokens, token{typ: tokenFalse, val: ident, pos: pos})
			case "within":
				tokens = append(tokens, token{typ: tokenWithin, val: ident, pos: pos})
			case "hours":
				tokens = append(tokens, token{typ: tokenHours, val: ident, pos: pos})
			case "minutes":
				tokens = append(tokens, token{typ: tokenMinutes, val: ident, pos: pos})
			case "seconds":
				tokens = append(tokens, token{typ: tokenSeconds, val: ident, pos: pos})
			default:
				tokens = append(tokens, token{typ: tokenIdent, val: ident, pos: pos})
			}

		default:
			return nil, syntaxError(l.src, pos, "unexpected character %q — this isn't part of any valid operator, keyword, or value", ch)
		}
	}

	return tokens, nil
}
