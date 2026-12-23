package localfs

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWrite(t *testing.T) {
	t.Parallel()

	t.Run("writes content from a reader", func(t *testing.T) {
		lfs := newTestFS(t)
		content := "streamed file content"

		err := lfs.Write("fromreader.txt", strings.NewReader(content))
		require.NoError(t, err)

		got, readErr := os.ReadFile(lfs.Resolve("fromreader.txt"))
		require.NoError(t, readErr)
		require.Equal(t, content, string(got))
	})

	t.Run("overwrites existing file", func(t *testing.T) {
		lfs := newTestFS(t)
		require.NoError(t, os.WriteFile(lfs.Resolve("existing.txt"), []byte("old content here"), 0644))

		err := lfs.Write("existing.txt", strings.NewReader("new"))
		require.NoError(t, err)

		got, readErr := os.ReadFile(lfs.Resolve("existing.txt"))
		require.NoError(t, readErr)
		require.Equal(t, "new", string(got))
	})

	t.Run("errors when parent directory does not exist", func(t *testing.T) {
		lfs := newTestFS(t)

		err := lfs.Write(filepath.Join("missingdir", "file.txt"), strings.NewReader("data"))
		require.Error(t, err)
	})

	t.Run("handles empty reader", func(t *testing.T) {
		lfs := newTestFS(t)

		err := lfs.Write("empty.txt", strings.NewReader(""))
		require.NoError(t, err)

		got, readErr := os.ReadFile(lfs.Resolve("empty.txt"))
		require.NoError(t, readErr)
		require.Empty(t, got)
	})
}

func TestRemove(t *testing.T) {
	t.Parallel()

	t.Run("removes an existing file", func(t *testing.T) {
		lfs := newTestFS(t)
		require.NoError(t, os.WriteFile(lfs.Resolve("toremove.txt"), []byte("data"), 0644))

		err := lfs.Remove("toremove.txt")
		require.NoError(t, err)

		_, statErr := os.Stat(lfs.Resolve("toremove.txt"))
		require.True(t, os.IsNotExist(statErr))
	})

	t.Run("removes a directory and its contents", func(t *testing.T) {
		lfs := newTestFS(t)
		require.NoError(t, lfs.Mkdir("dirtoremove"))
		require.NoError(t, os.WriteFile(lfs.Resolve(filepath.Join("dirtoremove", "nested.txt")), []byte("data"), 0644))

		err := lfs.Remove("dirtoremove")
		require.NoError(t, err)

		_, statErr := os.Stat(lfs.Resolve("dirtoremove"))
		require.True(t, os.IsNotExist(statErr))
	})

	t.Run("does not error when path does not exist", func(t *testing.T) {
		lfs := newTestFS(t)

		err := lfs.Remove("never-existed.txt")
		require.NoError(t, err)
	})
}

func TestCopy(t *testing.T) {
	t.Parallel()

	t.Run("copies file content to a new path", func(t *testing.T) {
		lfs := newTestFS(t)
		content := []byte("content to copy")
		require.NoError(t, os.WriteFile(lfs.Resolve("src.txt"), content, 0644))

		err := lfs.Copy("src.txt", "dst.txt")
		require.NoError(t, err)

		got, readErr := os.ReadFile(lfs.Resolve("dst.txt"))
		require.NoError(t, readErr)
		require.Equal(t, content, got)

		// source should be untouched
		srcStill, readErr := os.ReadFile(lfs.Resolve("src.txt"))
		require.NoError(t, readErr)
		require.Equal(t, content, srcStill)
	})

	t.Run("truncates destination if it already exists", func(t *testing.T) {
		lfs := newTestFS(t)
		require.NoError(t, os.WriteFile(lfs.Resolve("src.txt"), []byte("short"), 0644))
		require.NoError(t, os.WriteFile(lfs.Resolve("dst.txt"), []byte("this was much longer original content"), 0644))

		err := lfs.Copy("src.txt", "dst.txt")
		require.NoError(t, err)

		got, readErr := os.ReadFile(lfs.Resolve("dst.txt"))
		require.NoError(t, readErr)
		require.Equal(t, []byte("short"), got)
	})

	t.Run("errors when source file does not exist", func(t *testing.T) {
		lfs := newTestFS(t)

		err := lfs.Copy("missing.txt", "dst.txt")
		require.Error(t, err)
	})

	t.Run("errors when destination directory does not exist", func(t *testing.T) {
		lfs := newTestFS(t)
		require.NoError(t, os.WriteFile(lfs.Resolve("src.txt"), []byte("data"), 0644))

		err := lfs.Copy("src.txt", filepath.Join("missingdir", "dst.txt"))
		require.Error(t, err)
	})

	t.Run("copies large content correctly", func(t *testing.T) {
		lfs := newTestFS(t)
		content := bytes.Repeat([]byte("0123456789"), 100000) // 1MB
		require.NoError(t, os.WriteFile(lfs.Resolve("big-src.txt"), content, 0644))

		err := lfs.Copy("big-src.txt", "big-dst.txt")
		require.NoError(t, err)

		got, readErr := os.ReadFile(lfs.Resolve("big-dst.txt"))
		require.NoError(t, readErr)
		require.Equal(t, content, got)
	})
}
