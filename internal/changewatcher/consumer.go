package changewatcher

import (
	"time"

	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

const (
	// maxPendingChanges is how many changes can wait for a consumer to take them, with one more it cannot keep up
	maxPendingChanges = 2

	// minSendTimeoutWait groups the consumers that time out at almost the same time
	minSendTimeoutWait = 50 * time.Millisecond
)

// consumer has no goroutine of its own, as there can be very many of them:
// the polling goroutine sends to it, and another one, for all of them, closes it when it does not take what was sent
type consumer struct {
	id        uint64
	contentId uint64

	// buffered, as the sends to it never wait
	ch chan types.WatchResult

	// fromVersion is the latest known version when the consumer subscribed,
	// it receives only the changes after it, even when the subscription is read from an earlier version
	// (shared with the other consumers, or kept from before all of them left)
	fromVersion uint64

	// subscribedAt is a server time, the keys that had expired before it were already missing for the consumer
	subscribedAt time.Time

	// releaseCtx stops waiting for the context of the consumer to be done, false when it already is
	releaseCtx func() bool

	// sent is how many results were sent, including the ones not taken yet
	sent uint64
	// awaited is the result that must be taken for the consumer to not time out, counted as in sent.
	// It is 0 when the consumer is not in the awaiting queue
	awaited uint64

	// lastSentAt is when the last result was sent, relative to Client.startedAt
	lastSentAt time.Duration

	// idleAt is when the consumer is checked for being idle, relative to Client.startedAt,
	// idleIndex is its position in the heap, notIdleIndex when it is not in it
	idleAt    time.Duration
	idleIndex int

	// onlySnapshotSent is true when the last result was sent only for its snapshot
	onlySnapshotSent bool

	isClosed bool
}

// awaitingConsumer has a result that must be taken before the deadline, which is relative to Client.startedAt
type awaitingConsumer struct {
	consumer *consumer
	deadline time.Duration
}

// send never waits, false when the consumer cannot keep up.
// The caller holds mu, for reading is enough: a subscription is sent to by a single goroutine at a time
func (c *Client) send(cons *consumer, result types.WatchResult) bool {
	if cons.onlySnapshotSent {
		// the result has a newer snapshot, the previous one must not take the place of a change.
		// Nothing else was sent after it, so it is the only one that can be pending
		select {
		case <-cons.ch:
			cons.sent--
		default:
		}
		cons.onlySnapshotSent = false
	}

	select {
	case cons.ch <- result:
	default:
		return false
	}
	cons.sent++
	cons.lastSentAt = time.Since(c.startedAt)

	if cons.awaited == 0 {
		cons.awaited = cons.sent
		c.await(cons)
	}
	return true
}

// await adds the consumer to the end of the queue. All of them have the same timeout, so it is ordered by deadline
func (c *Client) await(cons *consumer) {
	c.awaitingMu.Lock()
	defer c.awaitingMu.Unlock()

	c.awaiting = append(c.awaiting, awaitingConsumer{
		consumer: cons,
		deadline: time.Since(c.startedAt) + c.sendTimeout,
	})
	if len(c.awaiting) != 1 {
		return
	}

	select {
	case c.awaitCh <- struct{}{}:
	default:
	}
}

// scheduleSendTimeouts is apart from the polling, which can be waiting for the object storage
func (c *Client) scheduleSendTimeouts() {
	go func() {
		defer close(c.sendTimeoutsDone)

		timer := time.NewTimer(c.sendTimeout)
		defer timer.Stop()

		for {
			// nil, which is never ready, while there is nothing pending
			var timeoutCh <-chan time.Time
			if wait, ok := c.untilSendTimeout(); ok {
				timer.Reset(wait)
				timeoutCh = timer.C
			}

			select {
			case <-c.stopCh:
				return
			case <-c.awaitCh:
			case <-timeoutCh:
				c.closeUnresponsive()
			}
		}
	}()
}

// nextAwaited removes and returns the first consumer of the queue whose deadline has passed, nil when there is none
func (c *Client) nextAwaited(now time.Duration) *consumer {
	c.awaitingMu.Lock()
	defer c.awaitingMu.Unlock()

	if len(c.awaiting) == 0 || c.awaiting[0].deadline > now {
		return nil
	}

	cons := c.awaiting[0].consumer
	c.awaiting[0] = awaitingConsumer{}
	c.awaiting = c.awaiting[1:]
	if len(c.awaiting) == 0 {
		c.awaiting = nil
	}
	return cons
}

// closeUnresponsive closes, with ErrCannotKeepUp, the consumers that have not taken a result within the send timeout.
// A consumer that took the awaited one gets the whole timeout again for the next that is still pending,
// so only a consumer that is slow but not stuck can take longer, up to twice the timeout
func (c *Client) closeUnresponsive() {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Since(c.startedAt)
	for {
		cons := c.nextAwaited(now)
		if cons == nil {
			return
		}
		if cons.isClosed {
			continue
		}

		taken := cons.sent - uint64(len(cons.ch))
		switch {
		case taken < cons.awaited:
			c.closeConsumerLocked(cons, ErrCannotKeepUp)
		case taken < cons.sent && !cons.onlySnapshotSent:
			cons.awaited = taken + 1
			c.await(cons)
		default:
			cons.awaited = 0
		}
	}
}

// untilSendTimeout returns how long to wait before calling closeUnresponsive, false when nothing is pending
func (c *Client) untilSendTimeout() (time.Duration, bool) {
	c.awaitingMu.Lock()
	defer c.awaitingMu.Unlock()

	if len(c.awaiting) == 0 {
		return 0, false
	}
	return max(c.awaiting[0].deadline-time.Since(c.startedAt), minSendTimeoutWait), true
}

// closeConsumer closes the consumer after replacing its pending results with the error, when there is one
func (c *Client) closeConsumer(cons *consumer, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.closeConsumerLocked(cons, err)
}

func (c *Client) closeConsumerLocked(cons *consumer, err error) {
	// it could have been closed for another reason in the meantime
	if cons.isClosed {
		return
	}
	cons.isClosed = true
	if cons.releaseCtx() {
		c.contextFuncs.Done()
	}
	c.removeConsumerLocked(cons)

	// nobody sends while the lock is held, so once the pending results are taken out there is room for the error
	for len(cons.ch) != 0 {
		select {
		case <-cons.ch:
		default:
		}
	}
	if err != nil {
		cons.ch <- types.WatchResult{Err: err}
	}
	close(cons.ch)
}
