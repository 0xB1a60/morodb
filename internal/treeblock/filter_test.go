package treeblock

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"
)

func numberedEntries(count int) []entry {
	entries := make([]entry, count)
	for i := range entries {
		entries[i] = entry{key: fmt.Sprintf("key%08d", i), rec: record{version: uint64(i), value: []byte("value")}}
	}
	return entries
}

// TestFilter_Sizes has every key in the filter for blocks of any size, the smallest ones are special cases of it
func TestFilter_Sizes(t *testing.T) {
	t.Parallel()

	for _, count := range []int{1, 2, 3, 4, 5, 10, 100, 1_000, 10_000, 200_000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			t.Parallel()

			entries := numberedEntries(count)
			r := openBlock(t, writeEntries(t, entries...).Path, CacheSize)
			require.True(t, r.useFilter)
			require.NoError(t, r.loadFilter())
			f := r.filter.Load()
			require.NotNil(t, f)
			for _, e := range entries {
				require.True(t, f.Contains(xxhash.Sum64String(e.key)))
			}

			wrong := 0
			for i := range 20_000 {
				if f.Contains(xxhash.Sum64String(fmt.Sprintf("absent%d", i))) {
					wrong++
				}
			}
			// 1 of 256 is expected
			require.Less(t, wrong, 2*20_000/256)
			if count >= 10_000 {
				require.Less(t, float64(r.filterSize)/float64(count), 1.3)
			}
		})
	}
}

// TestFilter_AbsentKeysReadNothing closes the file, so any read of a page fails
func TestFilter_AbsentKeysReadNothing(t *testing.T) {
	t.Parallel()

	r, err := Open(writeEntries(t, numberedEntries(50_000)...).Path, CacheSize)
	require.NoError(t, err)
	require.NoError(t, r.loadFilter())
	require.NoError(t, r.Close())

	failed := 0
	for i := range 10_000 {
		got, err := r.Exist(t.Context(), []string{fmt.Sprintf("key%08d-absent", i)})
		if err != nil {
			failed++
		}
		require.Empty(t, got)
	}
	require.Less(t, failed, 2*10_000/256)
}

// TestFilter_UsedSizes has the smallest cache which leaves enough for the pages
func TestFilter_UsedSizes(t *testing.T) {
	t.Parallel()

	filePath := writeEntries(t, numberedEntries(20_000)...).Path
	r := openBlock(t, filePath, CacheSize)
	filterSize := int64(r.filterSize)

	for size, want := range map[int64]bool{
		-1: false, 0: false, filterReserve - 1: false, filterReserve: false,
		filterReserve + filterSize - 1: false, filterReserve + filterSize: true, CacheSize: true,
	} {
		r := openBlock(t, filePath, size)
		require.Equal(t, want, r.useFilter, "size %d", size)

		// the pages and the filter together are not larger than the size
		pages := int64(len(r.cache.slots)) * pageSize
		if want {
			pages += filterSize
		}
		require.LessOrEqual(t, pages, max(0, size))

		require.NoError(t, r.loadFilter())
		require.Equal(t, want, r.filter.Load() != nil)
	}
}

func TestFilter_LoadsOnce(t *testing.T) {
	t.Parallel()

	r := openBlock(t, writeEntries(t, numberedEntries(100)...).Path, CacheSize)
	require.NoError(t, r.loadFilter())
	f := r.filter.Load()
	require.NoError(t, r.loadFilter())
	require.Same(t, f, r.filter.Load())

	// another one is loading it
	r = openBlock(t, writeEntries(t, numberedEntries(100)...).Path, CacheSize)
	r.filterLoading.Store(true)
	require.NoError(t, r.loadFilter())
	require.Nil(t, r.filter.Load())
}

// TestFilter_InvalidIsNeverUsed has filters with a right hash, which would be read out of their bounds
func TestFilter_InvalidIsNeverUsed(t *testing.T) {
	t.Parallel()

	content, err := os.ReadFile(writeEntries(t, numberedEntries(1_000)...).Path)
	require.NoError(t, err)
	footer := content[len(content)-footerSize:]
	offset, size := binary.LittleEndian.Uint64(footer[24:]), binary.LittleEndian.Uint64(footer[32:])
	segmentLength := binary.LittleEndian.Uint32(content[offset+8:])
	segmentCount := binary.LittleEndian.Uint32(content[offset+12:])

	tests := []struct {
		name          string
		segmentLength uint32
		segmentCount  uint32
		size          uint64
		want          string
	}{
		{name: "no segments", segmentLength: segmentLength, segmentCount: 0, size: size, want: "invalid filter"},
		{name: "more segments", segmentLength: segmentLength, segmentCount: segmentCount + 1, size: size, want: "invalid filter"},
		{name: "fewer segments", segmentLength: segmentLength, segmentCount: segmentCount - 1, size: size, want: "invalid filter"},
		{name: "most segments", segmentLength: segmentLength, segmentCount: 1<<32 - 1, size: size, want: "invalid filter"},
		{name: "empty segments", segmentLength: 0, segmentCount: segmentCount, size: size, want: "invalid filter"},
		{name: "longer segments", segmentLength: 2 * segmentLength, segmentCount: segmentCount, size: size, want: "invalid filter"},
		{name: "longest segments", segmentLength: 1 << 31, segmentCount: 1<<32 - 1, size: size, want: "invalid filter"},
		// as many slots as there are, but the length is not a power of two, which the mask needs
		{name: "one long segment", segmentLength: 100, segmentCount: 1, size: filterHeaderSize + 3*100 + 8, want: "invalid filter"},
		{name: "only the header", segmentLength: segmentLength, segmentCount: segmentCount, size: filterHeaderSize + 8, want: "invalid filter"},
		{name: "shorter than the header", segmentLength: segmentLength, segmentCount: segmentCount, size: filterHeaderSize + 7, want: "too small"},
		{name: "empty", segmentLength: segmentLength, segmentCount: segmentCount, size: 0, want: "too small"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			changed := slices.Clone(content)
			binary.LittleEndian.PutUint32(changed[offset+8:], tt.segmentLength)
			binary.LittleEndian.PutUint32(changed[offset+12:], tt.segmentCount)
			if tt.size >= 8 {
				hashed := changed[offset : offset+tt.size-8]
				binary.LittleEndian.PutUint64(changed[offset+tt.size-8:], xxhash.Sum64(hashed))
			}
			changedFooter := changed[len(changed)-footerSize:]
			binary.LittleEndian.PutUint64(changedFooter[32:], tt.size)
			binary.LittleEndian.PutUint64(changedFooter[64:], xxhash.Sum64(changedFooter[:64]))

			filePath := filepath.Join(t.TempDir(), "changed.block")
			require.NoError(t, os.WriteFile(filePath, changed, 0o600))
			r := openBlock(t, filePath, CacheSize)

			// a key that is there does not need it
			got, err := r.Get(t.Context(), []string{"key00000001"})
			require.NoError(t, err)
			require.Len(t, got, 1)
			for range 2 {
				_, err = r.Get(t.Context(), []string{"absent"})
				require.ErrorContains(t, err, tt.want)
				require.Nil(t, r.filter.Load())
			}
		})
	}
}
