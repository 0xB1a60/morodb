package changewatcher

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// elapse moves the time forward for the send timeouts
func elapse(c *Client, d time.Duration) {
	c.startedAt = c.startedAt.Add(-d)
}

func consumerOf(c *Client, contentId uint64) *consumer {
	return c.subscriptions[contentId].consumers[contentId]
}

func requireClosed(t *testing.T, ch <-chan types.WatchResult) {
	t.Helper()

	select {
	case result, open := <-ch:
		require.False(t, open, "received %+v", result)
	default:
		require.Fail(t, "not closed")
	}
}

func requireCannotKeepUp(t *testing.T, ch <-chan types.WatchResult) {
	t.Helper()

	select {
	case result := <-ch:
		require.Equal(t, types.WatchResult{Err: ErrCannotKeepUp}, result)
	default:
		require.Fail(t, "no error")
	}
	requireClosed(t, ch)
}

func TestSendTimeout_ResultIsNotTaken(t *testing.T) {
	t.Parallel()

	c := newTestClient([]types.KVGet{testKey("a")}, []types.KVGet{testKey("b")})
	stuck, healthy := consumerOf(c, 1), consumerOf(c, 2)

	require.True(t, c.send(stuck, types.WatchResult{HighVersion: 1}))
	require.True(t, c.send(healthy, types.WatchResult{HighVersion: 1}))
	<-healthy.ch

	elapse(c, c.sendTimeout-time.Second)
	c.closeUnresponsive()
	require.False(t, stuck.isClosed, "closed before the timeout")

	elapse(c, time.Second)
	c.closeUnresponsive()

	requireCannotKeepUp(t, stuck.ch)
	require.NotContains(t, c.subscriptions, uint64(1))
	require.False(t, c.keyIndex.has(testKey("a")))

	require.False(t, healthy.isClosed)
	require.Empty(t, c.awaiting)
	_, ok := c.untilSendTimeout()
	require.False(t, ok)

	// it is awaited again
	require.True(t, c.send(healthy, types.WatchResult{HighVersion: 2}))
	elapse(c, c.sendTimeout)
	c.closeUnresponsive()
	requireCannotKeepUp(t, healthy.ch)
}

func TestSendTimeout_LaterResultIsNotTaken(t *testing.T) {
	t.Parallel()

	c := newTestClient([]types.KVGet{testKey("a")})
	cons := consumerOf(c, 1)

	require.True(t, c.send(cons, types.WatchResult{HighVersion: 1}))
	require.True(t, c.send(cons, types.WatchResult{HighVersion: 2}))
	require.Len(t, c.awaiting, 1, "a consumer is awaited once")
	<-cons.ch

	// the first one was taken, so the second one gets its own timeout
	elapse(c, c.sendTimeout)
	c.closeUnresponsive()
	require.False(t, cons.isClosed)

	elapse(c, c.sendTimeout)
	c.closeUnresponsive()
	requireCannotKeepUp(t, cons.ch)
}

func TestSendTimeout_ClosedConsumerIsSkipped(t *testing.T) {
	t.Parallel()

	c := newTestClient([]types.KVGet{testKey("a")})
	cons := consumerOf(c, 1)

	require.True(t, c.send(cons, types.WatchResult{HighVersion: 1}))
	c.closeConsumer(cons, nil)
	// closing it again changes nothing
	c.closeConsumer(cons, ErrCannotKeepUp)
	requireClosed(t, cons.ch)

	elapse(c, c.sendTimeout)
	c.closeUnresponsive()
	require.Empty(t, c.awaiting)
}

func TestSendToConsumers_ConsumerThatCannotKeepUp(t *testing.T) {
	t.Parallel()

	c := newTestClient([]types.KVGet{testKey("a")})
	cons := consumerOf(c, 1)
	released := false
	cons.releaseCtx = func() bool {
		released = true
		return true
	}

	for version := range uint64(maxPendingChanges) {
		c.sendToConsumers(1, change{Values: []types.WatchedKV{{Version: version + 1}}, HighVersion: version + 1})
		require.False(t, cons.isClosed)
	}
	c.sendToConsumers(1, change{Values: []types.WatchedKV{{Version: 9}}, HighVersion: 9})

	requireCannotKeepUp(t, cons.ch)
	require.True(t, released, "the context still holds the consumer")
	require.Empty(t, c.subscriptions)
}

// the polling goroutine is not running, as when it waits for the object storage
func TestSendTimeout_DoesNotDependOnPolling(t *testing.T) {
	t.Parallel()

	c := newTestClient([]types.KVGet{testKey("a")})
	c.sendTimeout = 100 * time.Millisecond
	c.sendTimeoutsDone = make(chan struct{})
	c.scheduleSendTimeouts()
	defer func() {
		close(c.stopCh)
		<-c.sendTimeoutsDone
	}()

	cons := consumerOf(c, 1)
	c.sendToConsumers(1, change{Values: []types.WatchedKV{{Version: 1}}, HighVersion: 1})

	require.Eventually(t, func() bool {
		c.mu.RLock()
		defer c.mu.RUnlock()
		return cons.isClosed
	}, 10*time.Second, 10*time.Millisecond)
	requireCannotKeepUp(t, cons.ch)
}
