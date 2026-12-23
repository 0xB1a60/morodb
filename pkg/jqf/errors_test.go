package jqf

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSnippetWithCaret_Start(t *testing.T) {
	t.Parallel()

	require.Equal(t, "    a = 1\n    ^", snippetWithCaret("a = 1", 0))
}

func TestSnippetWithCaret_Middle(t *testing.T) {
	t.Parallel()

	require.Equal(t, "    a = 1\n      ^", snippetWithCaret("a = 1", 2))
}

func TestSnippetWithCaret_NegativeClampsToStart(t *testing.T) {
	t.Parallel()

	require.Equal(t, "    a = 1\n    ^", snippetWithCaret("a = 1", -5))
}

func TestSnippetWithCaret_PastEndClampsToEnd(t *testing.T) {
	t.Parallel()

	require.Equal(t, "    a = 1\n         ^", snippetWithCaret("a = 1", 100))
}

func TestSnippetWithCaret_ClampsByRunesNotBytes(t *testing.T) {
	t.Parallel()

	// "é" is 2 bytes but 1 rune, the caret must clamp to 3 runes, not 4 bytes
	require.Equal(t, "    aéb\n       ^", snippetWithCaret("aéb", 100))
}

func TestSnippetWithCaret_EmptySource(t *testing.T) {
	t.Parallel()

	require.Equal(t, "    \n    ^", snippetWithCaret("", 3))
}

func TestSyntaxError_IncludesMessageAndCaret(t *testing.T) {
	t.Parallel()

	err := syntaxError("a ? 1", 2, "unexpected %q", "?")
	require.Equal(t, "unexpected \"?\"\n\n    a ? 1\n      ^", err.Error())
}

func TestDescribeToken(t *testing.T) {
	t.Parallel()

	cases := []struct {
		tok  token
		want string
	}{
		{token{typ: tokenEOF}, "the end of the expression"},
		{token{typ: tokenIdent, val: "age"}, `"age"`},
		{token{typ: tokenString, val: "banana"}, `the text "banana"`},
		{token{typ: tokenNumber, val: "42"}, "the number 42"},
		{token{typ: tokenDate, val: "2025-01-01"}, "the date 2025-01-01"},
		{token{typ: tokenAnd, val: "AND"}, `the keyword "AND"`},
		{token{typ: tokenOr, val: "OR"}, `the keyword "OR"`},
		{token{typ: tokenNot, val: "not"}, `the keyword "not"`},
		{token{typ: tokenPresent, val: "present"}, `the keyword "present"`},
		{token{typ: tokenIncludes, val: "includes"}, `the keyword "includes"`},
		{token{typ: tokenStarts, val: "starts"}, `the keyword "starts"`},
		{token{typ: tokenEnds, val: "ends"}, `the keyword "ends"`},
		{token{typ: tokenContains, val: "contains"}, `the keyword "contains"`},
		{token{typ: tokenTrue, val: "true"}, `the keyword "true"`},
		{token{typ: tokenFalse, val: "false"}, `the keyword "false"`},
		{token{typ: tokenWithin, val: "within"}, `the keyword "within"`},
		{token{typ: tokenHours, val: "hours"}, `the keyword "hours"`},
		{token{typ: tokenMinutes, val: "minutes"}, `the keyword "minutes"`},
		{token{typ: tokenSeconds, val: "seconds"}, `the keyword "seconds"`},
		{token{typ: tokenDot, val: "."}, `"."`},
		{token{typ: tokenLBracket, val: "["}, `"["`},
		{token{typ: tokenRBracket, val: "]"}, `"]"`},
		{token{typ: tokenFanOut, val: "[]"}, `"[]"`},
		{token{typ: tokenEq, val: "="}, `"="`},
		{token{typ: tokenNeq, val: "!="}, `"!="`},
		{token{typ: tokenGt, val: ">"}, `">"`},
		{token{typ: tokenLt, val: "<"}, `"<"`},
		{token{typ: tokenGte, val: ">="}, `">="`},
		{token{typ: tokenLte, val: "<="}, `"<="`},
		{token{typ: tokenLParen, val: "("}, `"("`},
		{token{typ: tokenRParen, val: ")"}, `")"`},
		{token{typ: tokenType(9999), val: "?"}, `"?"`},
	}
	for _, c := range cases {
		require.Equal(t, c.want, describeToken(c.tok), "token %v", c.tok)
	}
}

func TestDescribeTokenType_EOF(t *testing.T) {
	t.Parallel()

	require.Equal(t, "the end of the expression", describeTokenType(tokenEOF))
}

func TestDescribeTokenType_UsesTypeName(t *testing.T) {
	t.Parallel()

	require.Equal(t, "NUMBER", describeTokenType(tokenNumber))
}

func TestDescribeTokenType_Unknown(t *testing.T) {
	t.Parallel()

	require.Equal(t, "tokenType(9999)", describeTokenType(tokenType(9999)))
}

// whitespace is insignificant, so an expression may span lines: the caret must sit under the fault on its own line
func TestSyntaxErrorCaretOnMultiLineExpression(t *testing.T) {
	t.Parallel()

	_, err := Parse("a = 1 AND\nb ? 2")
	require.Error(t, err)
	lines := strings.Split(err.Error(), "\n")
	caret := []rune(lines[len(lines)-1])
	above := []rune(lines[len(lines)-2])
	col := strings.IndexRune(string(caret), '^')
	col = len([]rune(string(caret)[:col]))
	require.Less(t, col, len(above), "caret is past the end of the line above it:\n%s", err)
	require.Equal(t, '?', above[col], "caret is not under the fault:\n%s", err)
}

// a tab is wider than one space, so the caret line must repeat the tabs of the source to stay aligned
func TestSyntaxErrorCaretAlignedAfterTabs(t *testing.T) {
	t.Parallel()

	_, err := Parse("a\t\t= ?")
	require.Error(t, err)
	lines := strings.Split(err.Error(), "\n")
	caret := []rune(lines[len(lines)-1])
	above := []rune(lines[len(lines)-2])
	for i, r := range above {
		if r == '?' {
			break
		}
		if r == '\t' {
			require.Equal(t, '\t', caret[i], "caret line does not keep the tab at rune %d:\n%s", i, err)
		}
	}
}

// the caret must point at the operator or the value that can't be ordered, not at the token after it
func TestOrderingOnNonOrderableValueCaret(t *testing.T) {
	t.Parallel()

	for _, expr := range []string{`x > true AND y = 1`, `x > "s" AND y = 1`} {
		_, err := Parse(expr)
		require.Error(t, err)
		lines := strings.Split(err.Error(), "\n")
		col := strings.IndexRune(lines[len(lines)-1], '^') - 4
		valueEnd := strings.Index(expr, " AND")
		require.True(t, col >= 2 && col < valueEnd, "caret at %d, outside the operator and value of %q:\n%s", col, expr, err)
	}
}

// an expression typed into a text box often ends with a newline: an error at its end must still show the last line
func TestSyntaxErrorAtEndAfterTrailingNewlineShowsLastLine(t *testing.T) {
	t.Parallel()

	_, err := Parse("a = 1 AND\n")
	require.Error(t, err)
	require.Contains(t, err.Error(), "    a = 1 AND\n", "the snippet lost the expression:\n%s", err)
}
