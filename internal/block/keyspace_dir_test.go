package block

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var hashedKeyspaceDirPattern = regexp.MustCompile(`^_[a-z2-7]{52}$`)

func TestKeyspaceDir_SafeIsUsedAsItIs(t *testing.T) {
	t.Parallel()

	for _, keyspace := range []string{
		"default",
		"a",
		"0",
		"-",
		"user_events",
		"user-events-2",
		"a_",
		strings.Repeat("a", 64),
	} {
		require.Equal(t, keyspace, KeyspaceDir(keyspace))
	}
}

func TestKeyspaceDir_UnsafeIsHashed(t *testing.T) {
	t.Parallel()

	for name, keyspace := range map[string]string{
		"empty":             "",
		"uppercase":         "Users",
		"leading _":         "_users",
		"only _":            "_",
		"dot":               ".",
		"parent directory":  "..",
		"escape":            "../escaped",
		"slash":             "a/b",
		"double slash":      "a//b",
		"backslash":         `a\b`,
		"space":             "a b",
		"quote":             "it's",
		"question mark":     "a?b",
		"hash":              "a#b",
		"percent":           "a%20b",
		"non-ascii":         "café",
		"longer than 64":    strings.Repeat("a", 65),
		"longest keyspace":  strings.Repeat("a", 1_024),
		"looks like hashed": "_" + strings.Repeat("a", 52),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := KeyspaceDir(keyspace)
			require.Regexp(t, hashedKeyspaceDirPattern, dir)
			require.Equal(t, dir, KeyspaceDir(keyspace), "not deterministic")
		})
	}
}

func TestKeyspaceDir_KnownHash(t *testing.T) {
	t.Parallel()

	// SHA-256 of "a/b", lowercase base32 without padding
	require.Equal(t, "_yfgn3qbt6zfz32ua5jtvz4uauak6m4srmcikkythqekt3rup5iiq", KeyspaceDir("a/b"))
}

func TestKeyspaceDir_DistinctKeyspacesDoNotShareDir(t *testing.T) {
	t.Parallel()

	keyspaces := []string{
		"a/b", "a//b", "A/b",
		"users", "Users", "_users",
		".", "..", "../escaped", "escaped",
		strings.Repeat("a", 64), strings.Repeat("a", 65),
	}

	dirs := make(map[string]string, len(keyspaces))
	for _, keyspace := range keyspaces {
		dir := KeyspaceDir(keyspace)

		other, ok := dirs[dir]
		require.False(t, ok, "%q and %q share the dir %q", keyspace, other, dir)
		dirs[dir] = keyspace
	}
}

func TestBasePath(t *testing.T) {
	t.Parallel()

	require.Equal(t, "blocks/users/brave_red_fox", BasePath(KeyspaceDir("users"), "brave_red_fox"))
	require.Equal(t, "blocks/"+KeyspaceDir("../escaped")+"/brave_red_fox", BasePath(KeyspaceDir("../escaped"), "brave_red_fox"))
}
