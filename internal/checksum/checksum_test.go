package checksum

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"
)

// wrongChecksum is a well-formed (16 hex chars) checksum that matches none of the test inputs.
const wrongChecksum = "0000000000000000"

func writeTempFile(t *testing.T, content []byte) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "checksum-test-*")
	require.NoError(t, err)

	_, err = f.Write(content)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	return f.Name()
}

func TestGenerateFromContent_KnownHash(t *testing.T) {
	t.Parallel()

	require.Equal(t, "26c7827d889f6da3", generateFromContent([]byte("hello")))
}

func TestGenerateFromContent_EmptyInput(t *testing.T) {
	t.Parallel()

	require.Equal(t, "ef46db3751d8e999", generateFromContent([]byte{}))
}

// "49" hashes to a value whose top nibble is zero; the hex output must stay 16 chars wide.
func TestGenerateFromContent_LeadingZeroIsPadded(t *testing.T) {
	t.Parallel()

	require.Equal(t, "0bfbbc8d2c79f71e", generateFromContent([]byte("49")))
}

func TestGenerateFromContent_Deterministic(t *testing.T) {
	t.Parallel()

	input := []byte("deterministic test")
	first := generateFromContent(input)
	second := generateFromContent(input)
	require.Equal(t, first, second)
}

func TestGenerateFromContent_DifferentInputsDifferentHashes(t *testing.T) {
	t.Parallel()

	require.NotEqual(t, generateFromContent([]byte("a")), generateFromContent([]byte("b")))
}

func TestGenerateFromFile_KnownHash(t *testing.T) {
	t.Parallel()

	got, err := Generate(writeTempFile(t, []byte("hello")))
	require.NoError(t, err)
	require.Equal(t, "26c7827d889f6da3", *got)
}

func TestGenerateFromFile_LeadingZeroIsPadded(t *testing.T) {
	t.Parallel()

	got, err := Generate(writeTempFile(t, []byte("49")))
	require.NoError(t, err)
	require.Equal(t, "0bfbbc8d2c79f71e", *got)
}

func TestGenerateFromFile_MatchesGenerateFromContent(t *testing.T) {
	t.Parallel()

	content := []byte("file content here")
	got, err := Generate(writeTempFile(t, content))
	require.NoError(t, err)
	require.Equal(t, generateFromContent(content), *got)
}

func TestGenerateFromFile_EmptyFile(t *testing.T) {
	t.Parallel()

	got, err := Generate(writeTempFile(t, []byte{}))
	require.NoError(t, err)
	require.Equal(t, generateFromContent([]byte{}), *got)
}

// Larger than io.Copy's internal buffer, so hashing must work across multiple reads.
func TestGenerateFromFile_LargeFile(t *testing.T) {
	t.Parallel()

	content := []byte(strings.Repeat("0123456789abcdef", 1<<16)) // 1 MiB
	got, err := Generate(writeTempFile(t, content))
	require.NoError(t, err)
	require.Equal(t, generateFromContent(content), *got)
}

func TestGenerateFromFile_NonExistentFile(t *testing.T) {
	t.Parallel()

	got, err := Generate(filepath.Join(t.TempDir(), "missing"))
	require.Nil(t, got)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestGenerateFromFile_Directory(t *testing.T) {
	t.Parallel()

	got, err := Generate(t.TempDir())
	require.Nil(t, got)
	require.Error(t, err)
}

func TestGenerateFromFile_ReturnsDifferentHashForDifferentContent(t *testing.T) {
	t.Parallel()

	h1, err := Generate(writeTempFile(t, []byte("content A")))
	require.NoError(t, err)
	h2, err := Generate(writeTempFile(t, []byte("content B")))
	require.NoError(t, err)
	require.NotEqual(t, *h1, *h2)
}

func TestVerify_CorrectChecksum(t *testing.T) {
	t.Parallel()

	content := []byte("verify me")
	require.NoError(t, Verify(writeTempFile(t, content), generateFromContent(content)))
}

func TestVerify_LeadingZeroChecksum(t *testing.T) {
	t.Parallel()

	require.NoError(t, Verify(writeTempFile(t, []byte("49")), "0bfbbc8d2c79f71e"))
}

func TestVerify_WrongChecksum(t *testing.T) {
	t.Parallel()

	require.Error(t, Verify(writeTempFile(t, []byte("some content")), wrongChecksum))
}

func TestVerify_EmptyExpected(t *testing.T) {
	t.Parallel()

	require.Error(t, Verify(writeTempFile(t, []byte("some content")), ""))
}

func TestVerify_NonExistentFile(t *testing.T) {
	t.Parallel()

	err := Verify(filepath.Join(t.TempDir(), "missing"), "doesnotmatter")
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestVerify_ErrorMessageContainsExpectedAndGot(t *testing.T) {
	t.Parallel()

	content := []byte("mismatch test")
	path := writeTempFile(t, content)
	expected := "aaaaaaaaaaaaaaaa"

	err := Verify(path, expected)
	require.Error(t, err)
	require.ErrorContains(t, err, expected)
	require.ErrorContains(t, err, generateFromContent(content))
}

// generateFromContent is an independent reference implementation (no file I/O).
func generateFromContent(content []byte) string {
	return fmt.Sprintf("%016x", xxhash.Sum64(content))
}

func TestGenerateFromFile_IsSixteenLowercaseHexChars(t *testing.T) {
	t.Parallel()

	re := regexp.MustCompile(`^[0-9a-f]{16}$`)
	for _, content := range []string{"", "a", "49", "hello", strings.Repeat("x", 100_000)} {
		got, err := Generate(writeTempFile(t, []byte(content)))

		require.NoError(t, err)
		require.Regexp(t, re, *got)
	}
}

func TestGenerateFromFile_ReturnsIndependentPointers(t *testing.T) {
	t.Parallel()

	path := writeTempFile(t, []byte("same"))

	a, err := Generate(path)
	require.NoError(t, err)
	b, err := Generate(path)
	require.NoError(t, err)

	require.NotSame(t, a, b)
	require.Equal(t, *a, *b)
}

func TestGenerateFromFile_ReflectsFileChanges(t *testing.T) {
	t.Parallel()

	path := writeTempFile(t, []byte("before"))
	before, err := Generate(path)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, []byte("after"), 0o600))
	after, err := Generate(path)
	require.NoError(t, err)

	require.NotEqual(t, *before, *after)
}

func TestGenerateFromFile_BinaryContent(t *testing.T) {
	t.Parallel()

	content := make([]byte, 4096)
	for i := range content {
		content[i] = byte(i)
	}

	got, err := Generate(writeTempFile(t, content))

	require.NoError(t, err)
	require.Equal(t, generateFromContent(content), *got)
}

func TestVerify_ExpectedIsCaseInsensitive(t *testing.T) {
	t.Parallel()

	content := []byte("case insensitive")
	expected := generateFromContent(content)

	require.NoError(t, Verify(writeTempFile(t, content), strings.ToUpper(expected)))
}

// The expected checksum has to match 1:1 (apart from letter case): padding is rejected.
func TestVerify_ExpectedWithSurroundingWhitespaceIsRejected(t *testing.T) {
	t.Parallel()

	content := []byte("whitespace")
	expected := generateFromContent(content)

	for name, padded := range map[string]string{
		"trailing newline": expected + "\n",
		"trailing crlf":    expected + "\r\n",
		"leading space":    "  " + expected,
		"both sides":       " \t" + expected + " \n",
	} {
		t.Run(name, func(t *testing.T) {
			err := Verify(writeTempFile(t, content), padded)

			require.Error(t, err)
			require.ErrorContains(t, err, "checksum mismatch")
		})
	}
}

func TestVerify_WrapsGenerationError(t *testing.T) {
	t.Parallel()

	err := Verify(filepath.Join(t.TempDir(), "missing"), wrongChecksum)

	require.Error(t, err)
	require.ErrorContains(t, err, "generating hash")
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestVerify_MismatchIsNotAFileError(t *testing.T) {
	t.Parallel()

	err := Verify(writeTempFile(t, []byte("content")), wrongChecksum)

	require.Error(t, err)
	require.ErrorContains(t, err, "checksum mismatch")
	require.NotErrorIs(t, err, fs.ErrNotExist)
}
