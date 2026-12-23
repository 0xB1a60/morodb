package compression

import (
	"math/bits"
	"sync"
)

// leveledBytePool contains pools for byte slices of various capacities.
//
//	pools[0] is for capacities from 0 to 256 bytes
//	pools[1] is for capacities from 257 to 512 bytes
//	pools[2] is for capacities from 513 to 1024 bytes
//	...
//	pools[n] is for capacities from 2^(n+7)+1 to 2^(n+8)
//
// The maximum cached capacity is limited to 2^17 (128 KiB), since caching
// larger byte slices usually provides little performance benefit while
// increasing memory retention.
type leveledBytePool struct {
	pools [10]sync.Pool
}

// The implementation is inspired by VictoriaMetrics' bytebufferpool and is
// optimized for high-throughput scenarios where short-lived byte slices of
// varying sizes are frequently allocated.

// poolGet returns a byte slice with capacity >= dataLen.
//
// The returned slice always has length 0.
// If dataLen exceeds the maximum pool capacity, the returned slice capacity
// will be capped to the largest pool size.
func (lbp *leveledBytePool) get(dataLen int) *ReusableBytes {
	id, _ := lbp.getPoolIDAndCapacity(dataLen)

	// Try to get a buffer from the matching pool first, then fall back to the
	// next larger pool to reduce allocations under contention.
	for range 2 {
		if id < 0 || id >= len(lbp.pools) {
			break
		}
		if v := lbp.pools[id].Get(); v != nil {
			return v.(*ReusableBytes)
		}
		id++
	}

	// Requested size is bigger than possibly provided, the consumer should allocate according to it's needs
	return nil
}

// put returns b to the pool for reuse.
//
// The slice length is reset to zero before being put back.
// Byte slices with capacities larger than the maximum pool capacity are
// silently discarded.
func (lbp *leveledBytePool) put(b *ReusableBytes) {
	capacity := cap(b.B)
	id, poolCapacity := lbp.getPoolIDAndCapacity(capacity)

	// Only store the buffer if it fits into the calculated pool capacity.
	if capacity <= poolCapacity {
		b.B = b.B[:0]
		lbp.pools[id].Put(b)
	}
}

// getPoolIDAndCapacity returns the pool index and the corresponding capacity
// for a given size.
//
// Sizes are rounded up to the nearest power-of-two multiple of 256 bytes.
// The returned pool index is capped to the last pool.
func (lbp *leveledBytePool) getPoolIDAndCapacity(size int) (int, int) {
	// Adjust size so exact multiples fall into the correct bucket.
	size--
	if size < 0 {
		size = 0
	}

	// Divide by the minimum bucket size (256 bytes).
	size >>= 8

	// Compute the pool index using the position of the highest set bit.
	id := bits.Len(uint(size))
	if id >= len(lbp.pools) {
		id = len(lbp.pools) - 1
	}

	// Each pool corresponds to a capacity of 2^(id+8) bytes.
	return id, 1 << (id + 8)
}
