package maintenance

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// a sync can download a block of the committed compaction before the compaction moves its own copy
func TestMergeMove_KeepsFilesAlreadyAtDestination(t *testing.T) {
	t.Parallel()

	src := filepath.Join(t.TempDir(), "src")
	dst := filepath.Join(t.TempDir(), "dst")
	require.NoError(t, os.MkdirAll(src, 0755))
	require.NoError(t, os.MkdirAll(dst, 0755))

	write := func(dir string, name string, content string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0600))
	}
	requireContent := func(name string, content string) {
		got, err := os.ReadFile(filepath.Join(dst, name))
		require.NoError(t, err)
		require.Equal(t, content, string(got))
	}

	write(src, "downloaded.block", "compacted")
	write(dst, "downloaded.block", "downloaded")
	write(src, "new.block", "compacted")

	require.NoError(t, mergeMove(t.Context(), src, dst))

	requireContent("downloaded.block", "downloaded")
	requireContent("new.block", "compacted")
}
