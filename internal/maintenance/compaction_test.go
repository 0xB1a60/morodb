package maintenance

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/locker"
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

func TestFindHighestCompactableVersion(t *testing.T) {
	t.Parallel()

	sm := changelog.StorageMetadata{LowVersion: 5, Version: 10}

	tests := map[string]struct {
		freezes  []uint64
		watchers []uint64
		want     uint64
	}{
		"nothing held":                  {want: 10},
		"freeze":                        {freezes: []uint64{7}, want: 7},
		"watcher":                       {watchers: []uint64{8}, want: 8},
		"lowest of all":                 {freezes: []uint64{9, 8}, watchers: []uint64{7, 9}, want: 7},
		"held at the latest version":    {freezes: []uint64{10}, want: 10},
		"held at the low version":       {freezes: []uint64{5}, want: 5},
		"freeze below the low version":  {freezes: []uint64{2}, want: 5},
		"watcher below the low version": {watchers: []uint64{1}, freezes: []uint64{9}, want: 5},
		"held after the synced version": {watchers: []uint64{12}, want: 10},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := &locker.Locker{
				SnapshotFreezes: make(map[string]locker.SnapshotFreeze),
				Watchers:        make(map[string]locker.Watcher),
			}
			for i, version := range tt.freezes {
				l.SnapshotFreezes[strconv.Itoa(i)] = locker.SnapshotFreeze{Version: version}
			}
			for i, version := range tt.watchers {
				l.Watchers[strconv.Itoa(i)] = locker.Watcher{Version: version}
			}

			require.Equal(t, tt.want, findHighestCompactableVersion(sm, l))
		})
	}
}
