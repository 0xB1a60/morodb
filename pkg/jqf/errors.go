package jqf

import (
	"fmt"
	"strings"
	"unicode"
)

// This file centralizes error formatting for parse/lex errors so a failed
// [Parse] call shows the offending part of the expression with a caret,
// plus a plain-English description, rather than a bare byte offset or
// Go-internal token-type name.

// syntaxError builds an error message with src rendered below it and a "^"
// caret under rune offset pos.
func syntaxError(src string, pos int, format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	return fmt.Errorf("%s\n\n%s", msg, snippetWithCaret(src, pos))
}

// snippetWithCaret renders the line of src holding rune offset pos with a
// "^" caret beneath it, pos clamped into [0, number of runes in src].
// Positions produced by the lexer are rune offsets (it scans the input as
// []rune), so the caret lines up for non-ASCII input as well. Only the line
// of the fault is shown, as an expression may span lines, and the caret line
// repeats its tabs, as a tab is wider than the space standing in for it.
// Of a long line, as one with a query vector, only the part around the fault
// is shown.
func snippetWithCaret(src string, pos int) string {
	runes := []rune(src)
	if pos < 0 {
		pos = 0
	}
	if pos > len(runes) {
		pos = len(runes)
	}

	lineAround := func(pos int) (int, int) {
		start := pos
		for start > 0 && runes[start-1] != '\n' {
			start--
		}
		end := pos
		for end < len(runes) && runes[end] != '\n' {
			end++
		}
		return start, end
	}
	start, end := lineAround(pos)
	// only the end of the input can sit on a blank line, as when it ends with a newline:
	// the caret then goes right after the last token, on the line that holds it
	if strings.TrimSpace(string(runes[start:end])) == "" {
		for pos > 0 && unicode.IsSpace(runes[pos-1]) {
			pos--
		}
		start, end = lineAround(pos)
	}

	const maxLine, shownBefore, shownAfter = 160, 60, 40
	var before, after string
	if end-start > maxLine {
		if pos-start > shownBefore {
			before, start = "…", pos-shownBefore
		}
		if end-pos > shownAfter {
			after, end = "…", pos+shownAfter
		}
	}

	var caret strings.Builder
	if before != "" {
		caret.WriteByte(' ')
	}
	for _, r := range runes[start:pos] {
		if r == '\t' {
			caret.WriteRune('\t')
		} else {
			caret.WriteByte(' ')
		}
	}
	return "    " + before + string(runes[start:end]) + after + "\n    " + caret.String() + "^"
}

// describeToken renders a token as a short phrase for error messages, e.g.
// "the end of the expression" for EOF, `the keyword "AND"`, or `"banana"`.
func describeToken(t token) string {
	switch t.typ {
	case tokenEOF:
		return "the end of the expression"
	case tokenIdent:
		return fmt.Sprintf("%q", t.val)
	case tokenString:
		return fmt.Sprintf("the text %q", t.val)
	case tokenNumber:
		return fmt.Sprintf("the number %s", t.val)
	case tokenDate:
		return fmt.Sprintf("the date %s", t.val)
	case tokenAnd, tokenOr, tokenNot, tokenPresent, tokenIncludes, tokenStarts,
		tokenEnds, tokenContains, tokenTrue, tokenFalse, tokenWithin, tokenHours,
		tokenMinutes, tokenSeconds:
		return fmt.Sprintf("the keyword %q", t.val)
	case tokenDot:
		return `"."`
	case tokenLBracket:
		return `"["`
	case tokenRBracket:
		return `"]"`
	case tokenFanOut:
		return `"[]"`
	case tokenEq:
		return `"="`
	case tokenNeq:
		return `"!="`
	case tokenGt:
		return `">"`
	case tokenLt:
		return `"<"`
	case tokenGte:
		return `">="`
	case tokenLte:
		return `"<="`
	case tokenLParen:
		return `"("`
	case tokenRParen:
		return `")"`
	case tokenComma:
		return `","`
	default:
		return fmt.Sprintf("%q", t.val)
	}
}

// describeTokenType renders a tokenType on its own as a short phrase, for
// places that only have a *kind* (not a concrete token) to describe.
// Deliberately unquoted, unlike describeToken's `"x"` style.
func describeTokenType(tt tokenType) string {
	switch tt {
	case tokenEOF:
		return "the end of the expression"
	default:
		return tt.String()
	}
}
