package snapshotfreezer

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

var ErrNotFound = fmt.Errorf("snapshot freeze not found")

// Client keeps the snapshot freezes in use and holds the locker's snapshot freeze
// at the lowest version and the earliest server time among them.
// A freeze that Freeze does not extend within the expire duration is dropped.
type Client struct {
	lockerClient *locker.Client

	mu      sync.Mutex
	freezes map[uuid.UUID]snapshotFreeze

	expireDuration time.Duration

	refreshCh chan struct{}

	stopCh  chan struct{}
	stopped chan struct{}
}

type snapshotFreeze struct {
	version    uint64
	serverTime time.Time

	lastRefresh time.Time
}

func New(lockerClient *locker.Client, expireDuration time.Duration) *Client {
	c := &Client{
		lockerClient:   lockerClient,
		freezes:        make(map[uuid.UUID]snapshotFreeze),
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

	// held until the locker has the point, otherwise a freeze acquired in between would be overwritten or released
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.freezes) == 0 {
		c.lockerClient.RemoveSnapshotFreeze()
		return
	}

	countBefore := len(c.freezes)
	maps.DeleteFunc(c.freezes, func(_ uuid.UUID, freeze snapshotFreeze) bool {
		return now.After(freeze.lastRefresh.Add(c.expireDuration))
	})
	droppedExpired := len(c.freezes) < countBefore

	lowestVersion, earliestServerTime, ok := lowestPoint(c.freezes)
	if ok {
		// always given, as acquiring a freeze lowers the point of the locker too, and that freeze can already be removed.
		// The locker ignores a point it already has
		c.lockerClient.UpdateSnapshotFreeze(lowestVersion, earliestServerTime)
	}

	if droppedExpired {
		c.requestRefresh()
	}
}

// lowestPoint returns the lowest version and the earliest server time of the freezes, ok is false when there are none.
// They are separate minimums: a snapshot decoded from text can pair any version with any time.
func lowestPoint(freezes map[uuid.UUID]snapshotFreeze) (uint64, time.Time, bool) {
	var lowestVersion uint64
	var earliestServerTime time.Time
	found := false
	for _, freeze := range freezes {
		if !found || freeze.version < lowestVersion {
			lowestVersion = freeze.version
		}
		if !found || freeze.serverTime.Before(earliestServerTime) {
			earliestServerTime = freeze.serverTime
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

// Freeze extends the freeze of the snapshot from now, or acquires one in the locker when it is not held.
// It returns whether the freeze was acquired by this call.
func (c *Client) Freeze(ctx context.Context, s types.SnapshotRead) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if freeze, ok := c.freezes[s.Id()]; ok {
		freeze.lastRefresh = time.Now()
		c.freezes[s.Id()] = freeze
		return false, nil
	}

	if err := c.lockerClient.AcquireSnapshotFreeze(ctx, s.Version(), s.ServerTime()); err != nil {
		return false, fmt.Errorf("acquiring snapshot freeze: %w", err)
	}

	c.freezes[s.Id()] = snapshotFreeze{
		version:     s.Version(),
		serverTime:  s.ServerTime(),
		lastRefresh: time.Now(),
	}

	c.requestRefresh()
	return true, nil
}

// Remove drops the freeze of id. The locker's freeze is released only when it was the last one,
// otherwise a refresh raises the frozen point.
func (c *Client) Remove(id uuid.UUID) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.freezes[id]; !ok {
		return ErrNotFound
	}
	delete(c.freezes, id)

	if len(c.freezes) == 0 {
		c.lockerClient.RemoveSnapshotFreeze()
		return nil
	}
	c.requestRefresh()
	return nil
}

func (c *Client) Close() {
	close(c.stopCh)
	<-c.stopped
}
