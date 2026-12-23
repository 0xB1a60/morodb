package localfs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
)

func TestMkdir(t *testing.T) {
	t.Parallel()

	t.Run("creates a single-level directory", func(t *testing.T) {
		lfs := newTestFS(t)

		err := lfs.Mkdir("newdir")
		require.NoError(t, err)

		info, statErr := os.Stat(lfs.Resolve("newdir"))
		require.NoError(t, statErr)
		require.True(t, info.IsDir())
	})

	t.Run("creates nested directories", func(t *testing.T) {
		lfs := newTestFS(t)

		err := lfs.Mkdir(filepath.Join("a", "b", "c"))
		require.NoError(t, err)

		info, statErr := os.Stat(lfs.Resolve("a", "b", "c"))
		require.NoError(t, statErr)
		require.True(t, info.IsDir())
	})

	t.Run("is idempotent when directory already exists", func(t *testing.T) {
		lfs := newTestFS(t)

		require.NoError(t, lfs.Mkdir("dup"))
		require.NoError(t, lfs.Mkdir("dup"))
	})

	t.Run("errors when path collides with an existing file", func(t *testing.T) {
		lfs := newTestFS(t)

		require.NoError(t, os.WriteFile(lfs.Resolve("blocker"), []byte("data"), 0644))

		err := lfs.Mkdir(filepath.Join("blocker", "subdir"))
		require.Error(t, err)
	})
}

func TestListFiles(t *testing.T) {
	t.Parallel()

	t.Run("lists files and directories", func(t *testing.T) {
		lfs := newTestFS(t)

		require.NoError(t, os.WriteFile(lfs.Resolve("a.txt"), []byte("a"), 0644))
		require.NoError(t, os.WriteFile(lfs.Resolve("b.txt"), []byte("b"), 0644))
		require.NoError(t, lfs.Mkdir("subdir"))

		names, err := lfs.ListFiles("")
		require.NoError(t, err)

		// lo.Keys follows the map's random iteration order
		require.ElementsMatch(t, []string{"a.txt", "b.txt"}, lo.Keys(names))
	})

	t.Run("returns empty slice for empty directory", func(t *testing.T) {
		lfs := newTestFS(t)

		names, err := lfs.ListFiles("")
		require.NoError(t, err)
		require.Empty(t, names)
	})

	t.Run("lists a nested subdirectory", func(t *testing.T) {
		lfs := newTestFS(t)

		require.NoError(t, lfs.Mkdir("sub"))
		require.NoError(t, os.WriteFile(lfs.Resolve(filepath.Join("sub", "nested.txt")), []byte("data"), 0644))

		names, err := lfs.ListFiles("sub")
		require.NoError(t, err)
		require.Equal(t, []string{"sub/nested.txt"}, lo.Keys(names))
	})

	t.Run("errors when directory does not exist", func(t *testing.T) {
		lfs := newTestFS(t)

		names, err := lfs.ListFiles("does-not-exist")
		require.Error(t, err)
		require.Nil(t, names)
	})
}
