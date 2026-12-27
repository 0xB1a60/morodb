package distributor

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

const mb = 1 << 20

// splitRows returns the calculated size of every block
func splitRows(t *testing.T, blockSize int64, valueSizes []int) []int64 {
	t.Helper()

	key := func(i int) string { return fmt.Sprintf("%09d", i) }

	s := newSplitter(blockSize)
	for i, valueSize := range valueSizes {
		s.add([]byte(key(i)), rowSize{key: 9, value: valueSize, version: 3})
	}
	starts := s.finish()

	var blocks []fileSize
	for i, valueSize := range valueSizes {
		if i == 0 || (len(starts) > 0 && starts[0] == key(i)) {
			if i > 0 {
				starts = starts[1:]
			}
			blocks = append(blocks, fileSize{})
		}
		blocks[len(blocks)-1].add(rowSize{key: 9, value: valueSize, version: 3})
	}
	require.Empty(t, starts)

	sizes := make([]int64, 0, len(blocks))
	for _, block := range blocks {
		sizes = append(sizes, block.bytes())
	}
	return sizes
}

func requireSizes(t *testing.T, wantMB []int64, got []int64) {
	t.Helper()

	require.Len(t, got, len(wantMB))
	for i, want := range wantMB {
		require.InDelta(t, want*mb, got[i], 0.2*mb, "block %d of %v", i, got)
	}
}

func TestSplitter_NoRows(t *testing.T) {
	t.Parallel()

	require.Empty(t, newSplitter(128*mb).finish())
}

func TestSplitter_EndsAtTheClosestKey(t *testing.T) {
	t.Parallel()

	// 126MB is closer to 128MB than 136MB
	requireSizes(t, []int64{126, 100}, splitRows(t, 128*mb, []int{116 * mb, 10 * mb, 10 * mb, 90 * mb}))
	// 131MB is closer to 128MB than 121MB
	requireSizes(t, []int64{131, 100}, splitRows(t, 128*mb, []int{116 * mb, 5 * mb, 10 * mb, 100 * mb}))
}

func TestSplitter_RowLargerThanBlock(t *testing.T) {
	t.Parallel()

	requireSizes(t, []int64{16, 16, 16}, splitRows(t, mb, []int{16 * mb, 16 * mb, 16 * mb}))
}

func TestSplitter_MergesSmallLastBlock(t *testing.T) {
	t.Parallel()

	// up to 10MB over the block size
	requireSizes(t, []int64{137}, splitRows(t, 128*mb, []int{128 * mb, 9 * mb}))
	requireSizes(t, []int64{128, 11}, splitRows(t, 128*mb, []int{128 * mb, 11 * mb}))
	requireSizes(t, []int64{128, 11}, splitRows(t, 128*mb, []int{128 * mb, 6 * mb, 5 * mb}))

	// only the last one
	requireSizes(t, []int64{128, 137}, splitRows(t, 128*mb, []int{128 * mb, 128 * mb, 9 * mb}))

	// a tenth of a small block size
	requireSizes(t, []int64{21}, splitRows(t, 20*mb, []int{20 * mb, mb}))
	requireSizes(t, []int64{20, 4}, splitRows(t, 20*mb, []int{20 * mb, 4 * mb}))
}

func TestSplitter_BlocksAreCloseToTheBlockSize(t *testing.T) {
	t.Parallel()

	const blockSize = 1 << 30

	for name, maxValueSize := range map[string]int{"small": 100_000, "largest": 16 * mb} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rnd := rand.New(rand.NewPCG(1, 2))
			valueSizes := make([]int, 0)
			for total := 0; total < 10*blockSize; total += valueSizes[len(valueSizes)-1] {
				valueSizes = append(valueSizes, 1+rnd.IntN(maxValueSize))
			}

			sizes := splitRows(t, blockSize, valueSizes)
			require.GreaterOrEqual(t, len(sizes), 9)
			for _, size := range sizes[:len(sizes)-1] {
				require.InDelta(t, blockSize, size, float64(maxValueSize)/2+2*pageSize)
				require.InDelta(t, blockSize, size, 10*mb)
			}
			require.LessOrEqual(t, sizes[len(sizes)-1], int64(blockSize+10*mb))
		})
	}
}
