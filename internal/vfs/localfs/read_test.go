package localfs

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExist(t *testing.T) {
	t.Parallel()

	t.Run("returns true for existing file", func(t *testing.T) {
		lfs := newTestFS(t)
		require.NoError(t, os.WriteFile(lfs.Resolve("present.txt"), []byte("data"), 0644))

		ok, err := lfs.Exist("present.txt")
		require.NoError(t, err)
		require.True(t, ok)
	})

	t.Run("returns true for existing directory", func(t *testing.T) {
		lfs := newTestFS(t)
		require.NoError(t, lfs.Mkdir("presentdir"))

		ok, err := lfs.Exist("presentdir")
		require.NoError(t, err)
		require.True(t, ok)
	})

	t.Run("returns false for missing file", func(t *testing.T) {
		lfs := newTestFS(t)

		ok, err := lfs.Exist("missing.txt")
		require.NoError(t, err)
		require.False(t, ok)
	})
}

func TestRead(t *testing.T) {
	t.Parallel()

	t.Run("reads back written content", func(t *testing.T) {
		lfs := newTestFS(t)
		want := []byte("hello world")
		require.NoError(t, os.WriteFile(lfs.Resolve("file.txt"), want, 0644))

		got, err := lfs.Read("file.txt")
		require.NoError(t, err)
		require.Equal(t, want, got)
	})

	t.Run("errors when file does not exist", func(t *testing.T) {
		lfs := newTestFS(t)

		_, err := lfs.Read("missing.txt")
		require.Error(t, err)
	})

	t.Run("reads an empty file", func(t *testing.T) {
		lfs := newTestFS(t)
		require.NoError(t, os.WriteFile(lfs.Resolve("empty.txt"), []byte{}, 0644))

		got, err := lfs.Read("empty.txt")
		require.NoError(t, err)
		require.Empty(t, got)
	})
}

func TestReader(t *testing.T) {
	t.Parallel()

	t.Run("returns a reader over the file contents", func(t *testing.T) {
		lfs := newTestFS(t)
		want := []byte("streamed content")
		require.NoError(t, os.WriteFile(lfs.Resolve("stream.txt"), want, 0644))

		r, err := lfs.Reader("stream.txt")
		require.NoError(t, err)
		require.NotNil(t, r)

		got, err := io.ReadAll(r)
		require.NoError(t, err)
		require.Equal(t, want, got)

		if closer, ok := r.(io.Closer); ok {
			require.NoError(t, closer.Close())
		}
	})

	t.Run("errors when file does not exist", func(t *testing.T) {
		lfs := newTestFS(t)

		r, err := lfs.Reader("missing.txt")
		require.Error(t, err)
		require.Nil(t, r)
	})
}

func TestStat(t *testing.T) {
	t.Parallel()

	t.Run("returns file info for an existing file", func(t *testing.T) {
		lfs := newTestFS(t)
		content := []byte("12345")
		require.NoError(t, os.WriteFile(lfs.Resolve("statme.txt"), content, 0644))

		info, err := lfs.Stat("statme.txt")
		require.NoError(t, err)
		require.NotNil(t, info)
		require.Equal(t, "statme.txt", info.Name())
		require.Equal(t, int64(len(content)), info.Size())
		require.False(t, info.IsDir())
	})

	t.Run("returns file info for a directory", func(t *testing.T) {
		lfs := newTestFS(t)
		require.NoError(t, lfs.Mkdir("statdir"))

		info, err := lfs.Stat("statdir")
		require.NoError(t, err)
		require.True(t, info.IsDir())
	})

	t.Run("errors when path does not exist", func(t *testing.T) {
		lfs := newTestFS(t)

		info, err := lfs.Stat(filepath.Join("nope", "nope.txt"))
		require.Error(t, err)
		require.Nil(t, info)
	})
}
