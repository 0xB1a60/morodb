package changewatcher

import (
	"container/heap"
	"time"

	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// notIdleIndex is the position of a consumer that is not in the heap
const notIdleIndex = -1

// sentExpiries is up to when the expired keys were sent, and to which consumers
type sentExpiries struct {
	// until is a server time
	until time.Time

	// lastConsumerId is of the last consumer that was added before they were sent. The expiries of a later one are
	// not included, even when they are from before until
	lastConsumerId uint64
}

// snapshotFor returns the snapshot from which the consumer can resume, once it was sent the changes up to the version
func snapshotFor(cons *consumer, version uint64, sent sentExpiries) types.SnapshotRead {
	until := sent.until
	if cons.id > sent.lastConsumerId {
		until = cons.subscribedAt
	}
	return types.NewSnapshotRead(max(version, cons.fromVersion), until)
}

// sendIdleSnapshots sends only a snapshot to the consumers of specific keys that were sent nothing for a while.
// All of them must have been sent the changes up to the version
func (c *Client) sendIdleSnapshots(version uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Since(c.startedAt)
	for len(c.idle) != 0 && c.idle[0].idleAt <= now {
		cons := c.idle[0]

		if idleAt := c.idleAt(cons.lastSentAt); idleAt > now {
			c.setIdleAtLocked(cons, idleAt)
			continue
		}

		// one with a pending result gets the snapshot of that result, and one that started from a version
		// that is not read yet has just been added
		if len(cons.ch) == 0 && cons.fromVersion <= version {
			c.sendOnlySnapshot(cons, snapshotFor(cons, version, c.sentExpiries))
		}
		c.setIdleAtLocked(cons, c.idleAt(now))
	}
}

// sendOnlySnapshot does not await the consumer: it could still be processing its previous result,
// and must not be dropped because of a result without changes. The caller holds mu and nothing is pending
func (c *Client) sendOnlySnapshot(cons *consumer, snapshot types.SnapshotRead) {
	cons.ch <- types.WatchResult{Snapshot: &snapshot}
	cons.sent++
	cons.lastSentAt = time.Since(c.startedAt)
	cons.onlySnapshotSent = true
}

// idleAt returns when a consumer is idle. The next poll is up to a pull interval later, so it is that much earlier
func (c *Client) idleAt(lastSentAt time.Duration) time.Duration {
	// never right away, as the same poll would find it idle again
	return lastSentAt + max(c.idleSnapshotInterval-c.pullInterval, 1)
}

func (c *Client) addIdleLocked(cons *consumer) {
	cons.idleAt = c.idleAt(cons.lastSentAt)
	heap.Push(&c.idle, cons)
}

func (c *Client) setIdleAtLocked(cons *consumer, idleAt time.Duration) {
	cons.idleAt = idleAt
	heap.Fix(&c.idle, cons.idleIndex)
}

func (c *Client) removeIdleLocked(cons *consumer) {
	if cons.idleIndex == notIdleIndex {
		return
	}
	heap.Remove(&c.idle, cons.idleIndex)
}

// idleHeap has the consumer that is checked first at the top
type idleHeap []*consumer

func (h *idleHeap) Len() int {
	return len(*h)
}

func (h *idleHeap) Less(i, j int) bool {
	return (*h)[i].idleAt < (*h)[j].idleAt
}

func (h *idleHeap) Swap(i, j int) {
	consumers := *h
	consumers[i], consumers[j] = consumers[j], consumers[i]
	consumers[i].idleIndex = i
	consumers[j].idleIndex = j
}

func (h *idleHeap) Push(x any) {
	cons := x.(*consumer)
	cons.idleIndex = len(*h)
	*h = append(*h, cons)
}

func (h *idleHeap) Pop() any {
	old := *h
	last := len(old) - 1
	cons := old[last]
	cons.idleIndex = notIdleIndex
	old[last] = nil
	*h = old[:last]

	// release the memory after all consumers have left
	if last == 0 {
		*h = nil
	}
	return cons
}
