package localfs

import (
	"strings"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
)

func TestRenameReserved(t *testing.T) {
	t.Parallel()

	for name, expected := range map[string]string{
		"con":                  "con~",
		"blocks/nul/a.block":   "blocks/nul~/a.block",
		"compaction/com1":      "compaction/com1~",
		"blocks/lpt9/a.idx":    "blocks/lpt9~/a.idx",
		"blocks/users/a.block": "blocks/users/a.block",
		"blocks/console":       "blocks/console",
		"blocks/com":           "blocks/com",
		"blocks/com10":         "blocks/com10",
		"blocks/com-":          "blocks/com-",
		"":                     "",
	} {
		require.Equal(t, expected, renameReserved(name))
	}
}

func TestRestoreReserved(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"con", "prn", "aux", "nul", "com1", "lpt0", "users"} {
		require.Equal(t, name, restoreReserved(renameReserved(name)))
	}
	require.Equal(t, "users~", restoreReserved("users~"))
}

// on Windows the directory has a different name on disk, the callers must not see it
func TestReservedNames(t *testing.T) {
	t.Parallel()

	lfs := newTestFS(t)
	for _, keyspace := range []string{"con", "nul", "aux", "com1"} {
		file := "blocks/" + keyspace + "/a.block"
		require.NoError(t, lfs.Mkdir("blocks/"+keyspace))
		require.NoError(t, lfs.Write(file, strings.NewReader(keyspace)))

		content, err := lfs.Read(file)
		require.NoError(t, err)
		require.Equal(t, keyspace, string(content))
	}

	files, err := lfs.ListFiles("blocks")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"blocks/con/a.block", "blocks/nul/a.block", "blocks/aux/a.block", "blocks/com1/a.block"},
		lo.Keys(files))
}
