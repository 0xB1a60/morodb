package treeblock

import (
	"math"
	"sync"
	"sync/atomic"
)

// cacheWays is how many places a page can be in
const cacheWays = 8

// cache holds the last used pages. A page can be only in one set of slots, so finding one takes neither a lock nor an
// allocation. An inner page is worth more than a leaf, as it leads to a few hundred of them, so a leaf never takes its
// place. The memory of a page is reused once nothing reads it, which is what the references count
type cache struct {
	// slots are the sets, one after the other. Without them nothing is kept
	slots []atomic.Pointer[frame]
	// hands are where the search for a slot of every set continues
	hands []atomic.Uint32

	// frames are not used by anything. They are only of this cache, as a frame is recognized by its offset
	frames sync.Pool
}

// noOffset is the offset of a frame whose page is not read yet
const noOffset = math.MaxUint64

// frame is the memory of a page. The buffer and the page can be used only while holding a reference
type frame struct {
	refs atomic.Int32
	// offset is set after the page was read. A reader can still have a pointer to the frame from the page it held before,
	// and would take the page while it is being read if the offset was set earlier
	offset atomic.Uint64
	inner  atomic.Bool
	// used is set on every hit, and spares the page once when a slot is needed
	used atomic.Bool

	raw  []byte
	page page
}

func newCache(size int64) *cache {
	sets := max(0, size/pageSize/cacheWays)
	return &cache{
		slots: make([]atomic.Pointer[frame], sets*cacheWays),
		hands: make([]atomic.Uint32, sets),
		frames: sync.Pool{
			New: func() any {
				return &frame{raw: make([]byte, pageSize)}
			},
		},
	}
}

func (c *cache) set(offset uint64) uint64 {
	return offset * 0x9E3779B97F4A7C15 >> 32 % uint64(len(c.hands))
}

func (c *cache) slotsOf(set uint64) []atomic.Pointer[frame] {
	return c.slots[set*cacheWays : (set+1)*cacheWays]
}

// get returns the page with a reference, or nil
func (c *cache) get(offset uint64) *frame {
	if len(c.hands) == 0 {
		return nil
	}

	slots := c.slotsOf(c.set(offset))
	for i := range slots {
		f := slots[i].Load()
		if f == nil || f.offset.Load() != offset || !f.acquire() {
			continue
		}
		// it could have been reused for another page before the reference was taken, but not after it
		if f.offset.Load() != offset {
			c.release(f)
			continue
		}
		if !f.used.Load() {
			f.used.Store(true)
		}
		return f
	}
	return nil
}

// newFrame returns a frame to read a page into, with a reference
func (c *cache) newFrame(size uint64, inner bool) *frame {
	f := c.frames.Get().(*frame)
	f.offset.Store(noOffset)
	if uint64(cap(f.raw)) < size {
		f.raw = make([]byte, size)
	}
	f.raw = f.raw[:size]
	f.inner.Store(inner)
	f.used.Store(false)
	f.refs.Store(1)
	return f
}

// add keeps the page, which must not change from now on. The caller still has to release its own reference
func (c *cache) add(offset uint64, f *frame) {
	// larger pages would make the size of the cache meaningless
	if len(c.hands) == 0 || cap(f.raw) > pageSize {
		return
	}

	f.offset.Store(offset)
	set := c.set(offset)
	slots := c.slotsOf(set)
	slot, old := slotToReplace(slots, &c.hands[set], f.inner.Load())
	if slot < 0 {
		return
	}

	f.refs.Add(1)
	if !slots[slot].CompareAndSwap(old, f) {
		// another page took the slot, this one is not kept
		f.refs.Add(-1)
		return
	}
	if old != nil {
		c.release(old)
	}
}

// slotToReplace returns an empty slot, or the next one with a leaf which was not used since the last time it was looked
// at. Without a leaf an inner page replaces another one the same way, while for a leaf there is no slot
func slotToReplace(slots []atomic.Pointer[frame], hand *atomic.Uint32, inner bool) (int, *frame) {
	hasLeaf := false
	for i := range slots {
		f := slots[i].Load()
		if f == nil {
			return i, nil
		}
		hasLeaf = hasLeaf || !f.inner.Load()
	}
	if !hasLeaf && !inner {
		return -1, nil
	}

	// a pass clears the marks, so the second one finds a page unless others are using all of them right now
	for range 2 * len(slots) {
		slot := int(hand.Add(1) % cacheWays)
		f := slots[slot].Load()
		if hasLeaf && f.inner.Load() {
			continue
		}
		if !f.used.Swap(false) {
			return slot, f
		}
	}
	return -1, nil
}

// acquire fails when the frame is not in use anymore
func (f *frame) acquire() bool {
	for {
		refs := f.refs.Load()
		if refs == 0 {
			return false
		}
		if f.refs.CompareAndSwap(refs, refs+1) {
			return true
		}
	}
}

func (c *cache) release(f *frame) {
	if f.refs.Add(-1) != 0 {
		return
	}
	// a large buffer is not worth keeping for the pages, which are almost never that large
	if cap(f.raw) <= pageSize {
		c.frames.Put(f)
	}
}
