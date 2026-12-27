package changewatcher

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

const testIdleSnapshotInterval = 5 * time.Minute

func requireOnlySnapshot(t *testing.T, ch <-chan types.WatchResult) types.SnapshotRead {
	t.Helper()

	select {
	case result := <-ch:
		require.NoError(t, result.Err)
		require.Empty(t, result.Values)
		require.NotNil(t, result.Snapshot)
		return *result.Snapshot
	default:
		require.FailNow(t, "no snapshot")
		return types.SnapshotRead{}
	}
}

func TestSnapshotFor(t *testing.T) {
	t.Parallel()

	subscribedAt, sentUntil := time.Unix(50, 0), time.Unix(100, 0)
	sent := sentExpiries{until: sentUntil, lastConsumerId: 5}

	for name, tc := range map[string]struct {
		id          uint64
		fromVersion uint64
		version     uint64
		serverTime  time.Time
	}{
		"added before the expired keys were sent": {id: 5, fromVersion: 3, version: 10, serverTime: sentUntil},
		// it could know of an expiry that was not sent
		"added after the expired keys were sent": {id: 6, fromVersion: 10, version: 10, serverTime: subscribedAt},
		"started from a later version":           {id: 6, fromVersion: 12, version: 12, serverTime: subscribedAt},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			snapshot := snapshotFor(&consumer{id: tc.id, fromVersion: tc.fromVersion, subscribedAt: subscribedAt}, 10, sent)
			require.Equal(t, tc.version, snapshot.Version())
			require.Equal(t, tc.serverTime, snapshot.ServerTime())
		})
	}
}

func TestSnapshot_PostponedExpiryKeepsTheEarlierTime(t *testing.T) {
	t.Parallel()

	a, b := testKey("a"), testKey("b")
	c := newTestClient([]types.KVGet{a, b})
	cons := consumerOf(c, 1)

	c.collectKeyChanges(nil, 4, 4, time.Unix(90, 0))

	// b expires at 99, but is not sent, as a consumer knows a version in which it could be extended
	c.keyIndex.setExpiry(b, 3, new(int64(99)))
	c.latestFromVersion = 6
	pending, _ := c.collectKeyChanges([]keyChange{{kv: types.WatchedKV{Keyspace: a.Keyspace, Key: a.Key, Version: 5}}}, 4, 5, time.Unix(100, 0))
	c.sendToConsumers(1, *pending[1])

	result := <-cons.ch
	require.Len(t, result.Values, 1)
	require.EqualValues(t, 5, result.Snapshot.Version())
	require.Equal(t, time.Unix(90, 0), result.Snapshot.ServerTime(), "resuming would skip the expired key")

	pending, _ = c.collectKeyChanges(nil, 5, 6, time.Unix(101, 0))
	c.sendToConsumers(1, *pending[1])

	result = <-cons.ch
	require.True(t, result.Values[0].IsDeleted)
	require.Equal(t, time.Unix(101, 0), result.Snapshot.ServerTime())
}

func TestSendIdleSnapshots(t *testing.T) {
	t.Parallel()

	c := newTestClient([]types.KVGet{testKey("a")}, []types.KVGet{testKey("b")})
	idle, active := consumerOf(c, 1), consumerOf(c, 2)
	c.collectKeyChanges(nil, 7, 7, time.Unix(100, 0))

	c.sendIdleSnapshots(7)
	require.Empty(t, idle.ch, "sent before the consumer was idle")

	elapse(c, testIdleSnapshotInterval/2)
	require.True(t, c.send(active, types.WatchResult{}))
	<-active.ch

	elapse(c, testIdleSnapshotInterval/2)
	c.sendIdleSnapshots(7)
	require.Empty(t, active.ch)
	snapshot := requireOnlySnapshot(t, idle.ch)
	require.EqualValues(t, 7, snapshot.Version())
	require.Equal(t, time.Unix(100, 0), snapshot.ServerTime())

	// once per interval
	c.sendIdleSnapshots(7)
	require.Empty(t, idle.ch)

	elapse(c, testIdleSnapshotInterval/2)
	c.sendIdleSnapshots(8)
	require.Empty(t, idle.ch)
	require.EqualValues(t, 8, requireOnlySnapshot(t, active.ch).Version())

	c.closeConsumer(idle, nil)
	c.closeConsumer(active, nil)
	require.Empty(t, c.idle)
}

func TestSendIdleSnapshots_EveryPollWhenThePullIntervalIsLonger(t *testing.T) {
	t.Parallel()

	c := newTestClient([]types.KVGet{testKey("a")})
	c.pullInterval = 2 * testIdleSnapshotInterval

	for range 3 {
		elapse(c, c.pullInterval)
		c.sendIdleSnapshots(1)
		requireOnlySnapshot(t, consumerOf(c, 1).ch)
		require.Empty(t, consumerOf(c, 1).ch)
	}
}

func TestSendIdleSnapshots_NeverMakeAConsumerTooSlow(t *testing.T) {
	t.Parallel()

	c := newTestClient([]types.KVGet{testKey("a")})
	cons := consumerOf(c, 1)

	// a consumer with a pending result is not sent a snapshot
	require.True(t, c.send(cons, types.WatchResult{}))
	elapse(c, testIdleSnapshotInterval)
	c.sendIdleSnapshots(1)
	require.Len(t, cons.ch, 1)
	<-cons.ch
	c.closeUnresponsive()

	// it does not have to be taken within the send timeout
	elapse(c, testIdleSnapshotInterval)
	c.sendIdleSnapshots(1)
	require.Len(t, cons.ch, 1)
	elapse(c, 10*c.sendTimeout)
	c.closeUnresponsive()
	require.False(t, cons.isClosed)

	// it does not take the place of a change
	for version := range uint64(maxPendingChanges) {
		require.True(t, c.send(cons, types.WatchResult{Values: []types.WatchedKV{{Version: version}}}))
	}
	require.Len(t, cons.ch, maxPendingChanges)
	require.Len(t, (<-cons.ch).Values, 1)

	// the changes still have to be taken
	elapse(c, c.sendTimeout)
	c.closeUnresponsive()
	elapse(c, c.sendTimeout)
	c.closeUnresponsive()
	requireCannotKeepUp(t, cons.ch)
}
