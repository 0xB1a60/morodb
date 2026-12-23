package jqf

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// shortenDiffPair — threshold behavior

func TestShortenDiffPairShortStringsUnchanged(t *testing.T) {
	t.Parallel()

	exp, act := shortenDiffPair("active", "archived")
	require.Equal(t, "active", exp)
	require.Equal(t, "archived", act)
}

func TestShortenDiffPairAtExactThresholdUnchanged(t *testing.T) {
	t.Parallel()

	s := strings.Repeat("a", diffShortenThreshold)
	exp, act := shortenDiffPair(s, s)
	require.Equal(t, exp, s, "expected no shortening at exactly the threshold length")
	require.Equal(t, s, act, "expected no shortening at exactly the threshold length")
}

// the threshold is documented in runes: 16 two-byte runes are below it
func TestShortenDiffPairThresholdCountsRunes(t *testing.T) {
	t.Parallel()

	expected := strings.Repeat("é", 15) + "a"
	actual := strings.Repeat("é", 15) + "b"
	exp, act := shortenDiffPair(expected, actual)
	require.Equal(t, expected, exp)
	require.Equal(t, actual, act)
}

func TestShortenDiffPairOneSideShortOneSideLong(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", 50)
	exp, act := shortenDiffPair("short", long)
	require.Equal(t, "short", exp, "expected both values unchanged when one side is short")
	require.Equal(t, long, act, "expected both values unchanged when one side is short")
}

// shortenDiffPair — the example from the request

func TestShortenDiffPairSpecExample(t *testing.T) {
	t.Parallel()

	expected := "active9999999999999999999999999999999999999999999999999999a999999"
	actual := "active9999999999999999999999999999999999999999999999999999b999999"

	expShown, actShown := shortenDiffPair(expected, actual)

	expPlain := stripANSI(expShown)
	actPlain := stripANSI(actShown)

	require.True(t, strings.HasPrefix(expPlain, "..."), "expected shortened string to start with an ellipsis, got %q", expPlain)
	require.Contains(t, expPlain, "999a999", "expected shortened string to contain the context around 'a'")
	require.Contains(t, actPlain, "999b999", "expected shortened string to contain the context around 'b'")
	require.Contains(t, expShown, ansiGreen+"a"+ansiReset, "expected the differing 'a' to be wrapped in green ANSI codes")
	require.Contains(t, actShown, ansiRed+"b"+ansiReset, "expected the differing 'b' to be wrapped in red ANSI codes")
}

func TestShortenDiffPairIncludesPositionForLongStrings(t *testing.T) {
	t.Parallel()

	expected := strings.Repeat("9", 30) + "a" + strings.Repeat("9", 30)
	actual := strings.Repeat("9", 30) + "b" + strings.Repeat("9", 30)
	expShown, actShown := shortenDiffPair(expected, actual)
	require.Contains(t, expShown, "position 30", "expected the byte position of the difference (30) to be included")
	require.Contains(t, actShown, "position 30", "expected the byte position of the difference (30) to be included")
}

func TestShortenDiffPairIdenticalLongStringsUnchanged(t *testing.T) {
	t.Parallel()

	s := strings.Repeat("identical-and-long-", 5)
	exp, act := shortenDiffPair(s, s)
	require.Equal(t, exp, s, "expected identical long strings to be returned unchanged (no differing rune to highlight)")
	require.Equal(t, s, act, "expected identical long strings to be returned unchanged (no differing rune to highlight)")
}

func TestShortenDiffPairOnePrefixOfOtherUnchanged(t *testing.T) {
	t.Parallel()

	short := strings.Repeat("a", 25)
	long := short + strings.Repeat("a", 25)
	exp, act := shortenDiffPair(short, long)
	require.Equal(t, exp, short, "expected a pure-prefix pair (no differing rune within the shorter length) to be returned unchanged")
	require.Equal(t, long, act, "expected a pure-prefix pair (no differing rune within the shorter length) to be returned unchanged")
}

func TestShortenDiffPairDifferenceNearStartNoLeadingEllipsis(t *testing.T) {
	t.Parallel()

	expected := "Xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	actual := "Yaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	expShown, _ := shortenDiffPair(expected, actual)
	plain := stripANSI(expShown)
	require.False(t, strings.HasPrefix(plain, "..."), "expected no leading ellipsis when the difference is at position 0, got %q", plain)
}

func TestShortenDiffPairDifferenceNearEndNoTrailingEllipsis(t *testing.T) {
	t.Parallel()

	expected := strings.Repeat("a", 30) + "X"
	actual := strings.Repeat("a", 30) + "Y"
	expShown, _ := shortenDiffPair(expected, actual)
	plain := stripANSI(expShown)
	core := plain
	if idx := strings.Index(core, " (at position"); idx >= 0 {
		core = core[:idx]
	}
	require.False(t, strings.HasSuffix(core, "..."), "expected no trailing ellipsis when the difference is at the last rune, got %q", core)
}

// formatValue

func TestFormatValueString(t *testing.T) {
	t.Parallel()

	require.Equal(t, "hello", formatValue("hello"))
}

func TestFormatValueFloat(t *testing.T) {
	t.Parallel()

	require.Equal(t, "42", formatValue(42.0))
	require.Equal(t, "3.14", formatValue(3.14))
}

func TestFormatValueBool(t *testing.T) {
	t.Parallel()

	require.Equal(t, "true", formatValue(true))
}

func TestFormatValueNil(t *testing.T) {
	t.Parallel()

	require.Equal(t, "<missing>", formatValue(nil))
}

// test helpers

func TestStripANSIHelperSanity(t *testing.T) {
	t.Parallel()

	colored := ansiGreen + "x" + ansiReset
	require.Equal(t, "x", stripANSI(colored))
}

func TestDiffShortenThresholdIsPositive(t *testing.T) {
	t.Parallel()

	require.Positive(t, diffShortenThreshold, "diffShortenThreshold must be positive")
	require.Equal(t, 20, diffShortenThreshold, "diffShortenThreshold should match the spec's ('length > 20')")
}

func TestPositionReportedAsPlainInteger(t *testing.T) {
	t.Parallel()

	expected := strings.Repeat("9", 25) + "a" + strings.Repeat("9", 25)
	actual := strings.Repeat("9", 25) + "b" + strings.Repeat("9", 25)
	expShown, _ := shortenDiffPair(expected, actual)
	start := strings.Index(expShown, "position ")
	require.GreaterOrEqual(t, start, 0, "expected a 'position N' substring")
	rest := expShown[start+len("position "):]
	end := strings.Index(rest, ")")
	require.GreaterOrEqual(t, end, 0, "expected a closing paren after the position number")
	numStr := rest[:end]
	_, err := strconv.Atoi(numStr)
	require.NoError(t, err, "position %q did not parse as an integer", numStr)
}
