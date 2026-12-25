package treeblock

import (
	"math/rand/v2"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func addPage(c *cache, offset uint64, size uint64, inner bool) {
	f := c.newFrame(size, inner)
	c.add(offset, f)
	c.release(f)
}

func hasPage(c *cache, offset uint64) bool {
	f := c.get(offset)
	if f == nil {
		return false
	}
	c.release(f)
	return true
}

func TestCache_Size(t *testing.T) {
	t.Parallel()

	for size, pages := range map[int64]int{
		-1 << 40: 0, -1: 0, 0: 0, 1: 0,
		cacheWays*pageSize - 1:   0,
		cacheWays * pageSize:     cacheWays,
		2*cacheWays*pageSize - 1: cacheWays,
		CacheSize:                CacheSize / pageSize,
	} {
		c := newCache(size)
		require.Len(t, c.slots, pages, "size %d", size)
		require.Len(t, c.hands, pages/cacheWays, "size %d", size)
	}
}

func TestCache_Disabled(t *testing.T) {
	t.Parallel()

	c := newCache(0)
	f := c.newFrame(100, false)
	require.Len(t, f.raw, 100)
	c.add(1, f)
	require.Equal(t, int32(1), f.refs.Load())
	c.release(f)
	require.False(t, hasPage(c, 1))
}

func TestCache_LargePageIsNotKept(t *testing.T) {
	t.Parallel()

	c := newCache(cacheWays * pageSize)
	f := c.newFrame(pageSize+1, true)
	require.Len(t, f.raw, pageSize+1)
	c.add(1, f)
	require.Equal(t, int32(1), f.refs.Load())
	c.release(f)
	require.False(t, hasPage(c, 1))

	// neither is its memory
	for range 100 {
		f = c.newFrame(1, false)
		require.Equal(t, pageSize, cap(f.raw))
	}

	addPage(c, 3, pageSize, false)
	require.True(t, hasPage(c, 3))
}

func TestCache_References(t *testing.T) {
	t.Parallel()

	c := newCache(cacheWays * pageSize)
	f := c.newFrame(1, false)
	require.Equal(t, int32(1), f.refs.Load())
	c.add(1, f)
	require.Equal(t, int32(2), f.refs.Load())
	same := c.get(1)
	require.Same(t, f, same)
	require.Equal(t, int32(3), f.refs.Load())
	c.release(same)
	c.release(f)
	require.Equal(t, int32(1), f.refs.Load())

	held := c.get(1)
	for offset := range uint64(20 * cacheWays) {
		addPage(c, 100+offset, 1, true)
	}
	// replaced, but its memory is not used for another page while it is held
	require.False(t, hasPage(c, 1))
	require.Equal(t, uint64(1), held.offset.Load())
	require.Equal(t, int32(1), held.refs.Load())
	c.release(held)
	require.False(t, held.acquire())
}

// TestCache_ReusedFrame looks for a page whose frame was reused for another one
func TestCache_ReusedFrame(t *testing.T) {
	t.Parallel()

	c := newCache(cacheWays * pageSize)
	addPage(c, 1, 1, false)
	f := c.get(1)
	c.release(f)

	f.offset.Store(2)
	require.Nil(t, c.get(1))
	require.Equal(t, int32(1), f.refs.Load())
	require.True(t, hasPage(c, 2))
}

// TestCache_PageBeingReadIsNotFound has a reader which still has the pointer to a frame from before it was reused, and looks
// for the page that is being read into it, or for the one that was in it
func TestCache_PageBeingReadIsNotFound(t *testing.T) {
	t.Parallel()

	c := newCache(cacheWays * pageSize)
	for {
		addPage(c, 1, 1, false)
		old := c.slots[0].Swap(nil)
		c.release(old)
		f := c.newFrame(1, false)
		if f != old {
			// the pool gives no guarantee to return the same one
			c.release(f)
			continue
		}

		// what the reader has seen in the slot
		c.slots[0].Store(f)
		require.Nil(t, c.get(1))
		require.Equal(t, int32(1), f.refs.Load())
		c.slots[0].Store(nil)

		c.add(1, f)
		require.True(t, hasPage(c, 1))
		return
	}
}

func TestCache_NewFrameIsClean(t *testing.T) {
	t.Parallel()

	c := newCache(0)
	for range 100 {
		f := c.newFrame(50, true)
		f.used.Store(true)
		c.release(f)

		f = c.newFrame(70, false)
		require.Equal(t, uint64(noOffset), f.offset.Load())
		require.Len(t, f.raw, 70)
		require.False(t, f.inner.Load())
		require.False(t, f.used.Load())
		require.Equal(t, int32(1), f.refs.Load())
		c.release(f)
	}
}

// TestCache_UsedPagesStay reads some pages again and again while others are read once
func TestCache_UsedPagesStay(t *testing.T) {
	t.Parallel()

	c := newCache(cacheWays * pageSize)
	hot := []uint64{1, 2, 3}
	for _, offset := range hot {
		addPage(c, offset, 1, false)
	}
	for offset := range uint64(1_000) {
		for _, h := range hot {
			require.True(t, hasPage(c, h), "page %d after %d others", h, offset)
		}
		addPage(c, 100+offset, 1, false)
	}
}

// TestCache_SetsAreUsedEvenly has pages next to each other, as the ones of a block are
func TestCache_SetsAreUsedEvenly(t *testing.T) {
	t.Parallel()

	c := newCache(CacheSize)
	for _, size := range []uint64{pageSize, 4_000, 4_090, 2_048, 100} {
		counts := make([]int, len(c.hands))
		pages := 100 * len(counts)
		for i := range pages {
			counts[c.set(uint64(i)*size)]++
		}
		for set, count := range counts {
			require.InDelta(t, 100, count, 60, "size %d, set %d", size, set)
		}
	}
}

// TestCache_Concurrent checks that a page which is held is never changed by others
func TestCache_Concurrent(t *testing.T) {
	t.Parallel()

	c := newCache(2 * cacheWays * pageSize)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			for range 50_000 {
				offset := rand.Uint64N(64)
				f := c.get(offset)
				if f == nil {
					f = c.newFrame(64, offset%4 == 0)
					for i := range f.raw {
						f.raw[i] = byte(offset)
					}
					c.add(offset, f)
				}
				if f.raw[0] != byte(offset) || f.raw[63] != byte(offset) {
					t.Errorf("page %d was changed while it is held", offset)
					return
				}
				c.release(f)
			}
		})
	}
	wg.Wait()

	for i := range c.slots {
		if f := c.slots[i].Load(); f != nil {
			require.Equal(t, int32(1), f.refs.Load())
		}
	}
}

func TestCache_GetDoesNotAllocate(t *testing.T) {
	c := newCache(cacheWays * pageSize)
	addPage(c, 1, 1, false)
	require.Zero(t, testing.AllocsPerRun(1_000, func() {
		c.release(c.get(1))
	}))
}
