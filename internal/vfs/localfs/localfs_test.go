package localfs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// newTestFS creates a LocalFS rooted at a fresh t.TempDir().
func newTestFS(t *testing.T) *LocalFS {
	t.Helper()
	baseDir := t.TempDir()
	lfs, err := New(baseDir)
	require.NoError(t, err)
	require.NotNil(t, lfs)
	return lfs
}

func TestNew(t *testing.T) {
	t.Parallel()

	t.Run("creates base dir if missing", func(t *testing.T) {
		parent := t.TempDir()
		baseDir := filepath.Join(parent, "does", "not", "exist", "yet")

		lfs, err := New(baseDir)
		require.NoError(t, err)
		require.NotNil(t, lfs)

		info, err := os.Stat(baseDir)
		require.NoError(t, err)
		require.True(t, info.IsDir())
	})

	t.Run("succeeds when base dir already exists", func(t *testing.T) {
		baseDir := t.TempDir()

		lfs, err := New(baseDir)
		require.NoError(t, err)
		require.NotNil(t, lfs)
	})

	t.Run("cleans up its write test file", func(t *testing.T) {
		baseDir := t.TempDir()

		_, err := New(baseDir)
		require.NoError(t, err)

		_, statErr := os.Stat(filepath.Join(baseDir, ".writetest"))
		require.True(t, os.IsNotExist(statErr), "expected .writetest to be removed after New()")
	})

	t.Run("fails when base dir is not writable", func(t *testing.T) {
		// a directory in place of the test file makes writing it fail on every system and for every user,
		// permissions do not: Windows ignores them on directories and root bypasses them
		baseDir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(baseDir, ".writetest"), 0755))

		_, err := New(baseDir)
		require.Error(t, err)
	})
}

func TestResolve(t *testing.T) {
	t.Parallel()

	lfs := &LocalFS{baseDir: "/base/dir"}

	t.Run("joins single path", func(t *testing.T) {
		require.Equal(t, filepath.FromSlash("/base/dir/file.txt"), lfs.Resolve("file.txt"))
	})

	t.Run("joins multiple path segments", func(t *testing.T) {
		require.Equal(t, filepath.FromSlash("/base/dir/sub/file.txt"), lfs.Resolve("sub", "file.txt"))
	})

	t.Run("cleans nested relative segments", func(t *testing.T) {
		require.Equal(t, filepath.FromSlash("/base/dir/file.txt"), lfs.Resolve("sub/../file.txt"))
	})

	t.Run("returns base dir when no args given", func(t *testing.T) {
		require.Equal(t, filepath.FromSlash("/base/dir"), lfs.Resolve())
	})

	t.Run("returns base dir when given empty string", func(t *testing.T) {
		require.Equal(t, filepath.FromSlash("/base/dir"), lfs.Resolve(""))
	})
}
