package snapshotfreezer

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/snapshot"
)

var ErrNotFound = fmt.Errorf("snapshot freeze not found")

// Client keeps the snapshot freezes in use and holds the locker's snapshot freeze
// at the lowest version and the earliest server time among them.
// A freeze that GetOrAdd does not extend within the expire duration is dropped.
type Client struct {
	lockerClient *locker.Client

	mu      sync.Mutex
	freezes map[string]SnapshotFreeze

	expireDuration time.Duration

	// the point last given to the locker, only the run goroutine uses them, so mu does not guard them
	sentVersion    uint64
	sentServerTime time.Time

	refreshCh chan struct{}

	stopCh  chan struct{}
	stopped chan struct{}
}

type SnapshotFreeze struct {
	Id         string
	Version    uint64
	ServerTime time.Time

	LastRefresh time.Time
}

func New(lockerClient *locker.Client, expireDuration time.Duration) *Client {
	c := &Client{
		lockerClient:   lockerClient,
		freezes:        make(map[string]SnapshotFreeze),
		expireDuration: expireDuration,
		refreshCh:      make(chan struct{}, 1),
		stopCh:         make(chan struct{}),
		stopped:        make(chan struct{}),
	}
	c.schedule()
	return c
}

func (c *Client) schedule() {
	// until the first refresh request, nothing has been frozen by this client
	const idleInterval = time.Minute
	ticker := time.NewTicker(idleInterval)

	go func() {
		defer close(c.stopped)
		defer ticker.Stop()

		for {
			select {
			case <-c.stopCh:
				return
			case <-ticker.C:
				c.refresh()
			case <-c.refreshCh:
				// once a freeze is added or an expired one dropped, the ticker stays on this interval
				const activeInterval = 5 * time.Second
				ticker.Reset(activeInterval)
				c.refresh()
			}
		}
	}()
}

// refresh drops the expired freezes and gives the locker the lowest point of the rest,
// or releases the locker's freeze when none are left.
func (c *Client) refresh() {
	now := time.Now()

	c.mu.Lock()
	if len(c.freezes) == 0 {
		c.mu.Unlock()
		c.lockerClient.RemoveSnapshotFreeze()
		return
	}

	countBefore := len(c.freezes)
	maps.DeleteFunc(c.freezes, func(_ string, freeze SnapshotFreeze) bool {
		return now.After(freeze.LastRefresh.Add(c.expireDuration))
	})
	droppedExpired := len(c.freezes) < countBefore

	lowestVersion, earliestServerTime, ok := lowestPoint(c.freezes)
	c.mu.Unlock()

	if ok {
		if c.sentVersion != lowestVersion || !c.sentServerTime.Equal(earliestServerTime) {
			c.lockerClient.UpdateSnapshotFreeze(lowestVersion, earliestServerTime)
			c.sentVersion = lowestVersion
			c.sentServerTime = earliestServerTime
		}
	}

	if droppedExpired {
		c.requestRefresh()
	}
}

// lowestPoint returns the lowest version and the earliest server time of the freezes, ok is false when there are none.
// They are separate minimums: a freeze created from an id can pair any version with any time.
func lowestPoint(freezes map[string]SnapshotFreeze) (uint64, time.Time, bool) {
	var lowestVersion uint64
	var earliestServerTime time.Time
	found := false
	for _, freeze := range freezes {
		if !found || freeze.Version < lowestVersion {
			lowestVersion = freeze.Version
		}
		if !found || freeze.ServerTime.Before(earliestServerTime) {
			earliestServerTime = freeze.ServerTime
		}
		found = true
	}
	return lowestVersion, earliestServerTime, found
}

// requestRefresh asks the goroutine for a refresh, a request already waiting covers this one.
func (c *Client) requestRefresh() {
	select {
	case c.refreshCh <- struct{}{}:
	default:
	}
}

// GetOrAdd returns the freeze of id and extends it from now,
// or decodes id and acquires a new freeze in the locker.
func (c *Client) GetOrAdd(ctx context.Context, id string) (*SnapshotFreeze, error) {
	c.mu.Lock()
	freeze, ok := c.freezes[id]
	if ok {
		// a freeze in use must not expire, extend it from now
		freeze.LastRefresh = time.Now()
		c.freezes[id] = freeze
	}
	c.mu.Unlock()

	if ok {
		return &freeze, nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	version, serverTime, err := snapshot.Decode(id)
	if err != nil {
		return nil, fmt.Errorf("decoding id %q: %w", id, err)
	}

	if err := c.lockerClient.AcquireSnapshotFreeze(ctx, version, serverTime); err != nil {
		return nil, fmt.Errorf("setting snapshot freeze version: %w", err)
	}

	freeze = SnapshotFreeze{
		Id:          id,
		Version:     version,
		ServerTime:  serverTime,
		LastRefresh: time.Now(),
	}

	c.freezes[id] = freeze

	c.requestRefresh()

	return &freeze, nil
}

// Add freezes the snapshot at version and serverTime, its id is encoded from both.
func (c *Client) Add(ctx context.Context, version uint64, serverTime time.Time) (*SnapshotFreeze, error) {
	id := snapshot.Encode(version, serverTime)
	return c.GetOrAdd(ctx, id)
}

// Remove drops the freeze of id. The locker's freeze is released only when it was the last one,
// otherwise the next refresh raises the frozen point.
func (c *Client) Remove(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.freezes[id]; !ok {
		return ErrNotFound
	}
	delete(c.freezes, id)

	if len(c.freezes) == 0 {
		c.lockerClient.RemoveSnapshotFreeze()
	}
	return nil
}

func (c *Client) Close() {
	close(c.stopCh)
	<-c.stopped
}
