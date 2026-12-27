package changewatcher

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// newTestClient has a subscription, with a single consumer, for every given keys. Their content-ids start from 1
func newTestClient(keysOf ...[]types.KVGet) *Client {
	c := &Client{
		subscriptions:        make(map[uint64]subscription),
		rangeSubscriptions:   make(map[uint64]struct{}),
		keyIndex:             newKeyIndex(),
		invokeCh:             make(chan struct{}, 1),
		stopCh:               make(chan struct{}),
		awaitCh:              make(chan struct{}, 1),
		sendTimeout:          5 * time.Second,
		pullInterval:         5 * time.Second,
		idleSnapshotInterval: testIdleSnapshotInterval,
		startedAt:            time.Now(),
	}
	for i, keys := range keysOf {
		contentId := uint64(i + 1)
		c.subscriptions[contentId] = subscription{
			wf: types.WatchSpecificKeys(keys),
			consumers: map[uint64]*consumer{contentId: {
				id:         contentId,
				contentId:  contentId,
				ch:         make(chan types.WatchResult, maxPendingChanges),
				releaseCtx: func() bool { return true },
				idleIndex:  notIdleIndex,
			}},
		}
		c.lastConsumerId.Store(contentId)
		c.addIdleLocked(c.subscriptions[contentId].consumers[contentId])
		c.contextFuncs.Add(1)
		c.keyIndex.add(contentId, keys)
	}
	return c
}

func TestCollectKeyChanges_ChangesAndExpiredKeysAreGroupedBySubscription(t *testing.T) {
	t.Parallel()

	a, b := testKey("a"), testKey("b")
	c := newTestClient([]types.KVGet{a}, []types.KVGet{a, b}, []types.KVGet{testKey("c")})
	c.keyIndex.setExpiry(b, 3, new(int64(99)))

	changed := types.WatchedKV{Keyspace: a.Keyspace, Key: a.Key, Version: 11, Value: []byte(`{}`)}
	expired := types.WatchedKV{Keyspace: b.Keyspace, Key: b.Key, Version: 3, IsDeleted: true}

	pending, failed := c.collectKeyChanges([]keyChange{{kv: changed}}, 10, 11, time.Unix(100, 0))
	require.Empty(t, failed)
	sent := sentExpiries{until: time.Unix(100, 0), lastConsumerId: 3}
	require.Equal(t, map[uint64]*change{
		1: {values: []types.WatchedKV{changed}, lowVersion: 10, highVersion: 11, sentExpiries: sent},
		2: {values: []types.WatchedKV{changed, expired}, lowVersion: 10, highVersion: 11, expiredAt: []int64{99}, sentExpiries: sent},
	}, pending)

	// an expired key is sent once
	pending, _ = c.collectKeyChanges(nil, 11, 11, time.Unix(200, 0))
	require.Empty(t, pending)
}

func TestCollectKeyChanges_ChangeInTheSamePollCancelsTheExpiry(t *testing.T) {
	t.Parallel()

	a := testKey("a")
	c := newTestClient([]types.KVGet{a})
	c.keyIndex.setExpiry(a, 3, new(int64(99)))

	pending, _ := c.collectKeyChanges([]keyChange{
		{kv: types.WatchedKV{Keyspace: a.Keyspace, Key: a.Key, Version: 4}, expiresAt: new(int64(500))},
	}, 3, 4, time.Unix(100, 0))
	require.Len(t, pending[1].values, 1)
	require.EqualValues(t, 4, pending[1].values[0].Version)
	require.False(t, pending[1].values[0].IsDeleted)
}

func TestCollectKeyChanges_FailedChangeAffectsOnlyItsSubscriptions(t *testing.T) {
	t.Parallel()

	a, b := testKey("a"), testKey("b")
	c := newTestClient([]types.KVGet{a, b}, []types.KVGet{b})

	readErr := fmt.Errorf("unreadable")
	pending, failed := c.collectKeyChanges([]keyChange{
		{kv: types.WatchedKV{Keyspace: a.Keyspace, Key: a.Key, Version: 2}, err: readErr},
		{kv: types.WatchedKV{Keyspace: b.Keyspace, Key: b.Key, Version: 2}},
	}, 1, 2, time.Unix(100, 0))
	require.Equal(t, map[uint64]error{1: readErr}, failed)
	require.Len(t, pending, 1)
	require.Contains(t, pending, uint64(2))
}

func TestCollectKeyChanges_WaitsForTheVersionOfTheLatestConsumer(t *testing.T) {
	t.Parallel()

	a := testKey("a")
	c := newTestClient([]types.KVGet{a})
	c.keyIndex.setExpiry(a, 3, new(int64(99)))
	// it knows a version in which the key could be extended
	c.latestFromVersion = 5

	pending, _ := c.collectKeyChanges(nil, 4, 4, time.Unix(100, 0))
	require.Empty(t, pending)
	require.Len(t, c.invokeCh, 1, "no poll was requested")

	pending, _ = c.collectKeyChanges(nil, 4, 5, time.Unix(100, 0))
	require.Len(t, pending[1].values, 1)
}

func TestDropSubscriptions(t *testing.T) {
	t.Parallel()

	c := newTestClient([]types.KVGet{testKey("a")}, []types.KVGet{testKey("b")})
	dropped, kept := c.subscriptions[1].consumers[1].ch, c.subscriptions[2].consumers[2].ch
	// replaced by the error
	dropped <- types.WatchResult{}

	readErr := fmt.Errorf("unreadable")
	c.dropSubscriptions([]uint64{1, 404}, readErr)

	require.Equal(t, types.WatchResult{Err: readErr}, <-dropped)
	_, open := <-dropped
	require.False(t, open)
	require.Empty(t, kept)
	require.Equal(t, []uint64{2}, c.keySubscriptions())
	require.False(t, c.keyIndex.has(testKey("a")))
}

func TestResultFor(t *testing.T) {
	t.Parallel()

	third, fourth := types.WatchedKV{Version: 3}, types.WatchedKV{Version: 4}
	expired := types.WatchedKV{Version: 1, IsDeleted: true}
	ch := change{
		values:      []types.WatchedKV{third, fourth, expired},
		lowVersion:  2,
		highVersion: 4,
		expiredAt:   []int64{100},
	}

	for name, tc := range map[string]struct {
		fromVersion  uint64
		subscribedAt int64
		values       []types.WatchedKV
		received     bool
	}{
		"everything":                   {2, 50, ch.values, true},
		"subscribed when it expired":   {2, 100, ch.values, true},
		"expired before subscribing":   {2, 101, []types.WatchedKV{third, fourth}, true},
		"later version":                {3, 50, []types.WatchedKV{fourth, expired}, true},
		"only the expired key is new":  {9, 50, []types.WatchedKV{expired}, true},
		"everything was already known": {4, 101, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, ok := resultFor(ch, &consumer{fromVersion: tc.fromVersion, subscribedAt: time.Unix(tc.subscribedAt, 0)})
			require.Equal(t, tc.received, ok)
			require.ElementsMatch(t, tc.values, got)
		})
	}
}
