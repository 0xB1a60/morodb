package locker

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

var (
	ErrMaintenanceAlreadyRunning = fmt.Errorf("maintenance is already running")
	ErrCompactionRunning         = fmt.Errorf("compaction is running")
)

// frozenPoint is how far back the freezes of the instance hold the compaction: the lowest version, and the earliest
// server time, as a freeze checks expiration against its own server time
type frozenPoint struct {
	version    uint64
	serverTime time.Time
}

func (f frozenPoint) equal(other frozenPoint) bool {
	return f.version == other.version && f.serverTime.Equal(other.serverTime)
}

// AcquireSnapshotFreeze lowers how far back the instance holds the compaction and writes it to the locker before
// returning, it fails with ErrCompactionRunning when a compaction already holds the maintenance lock
func (c *Client) AcquireSnapshotFreeze(ctx context.Context, version uint64, serverTime time.Time) error {
	// the freezes already held keep the compaction back too, the version and the time are lowered separately,
	// as snapshots are decoded from text, a lower version does not have to come with an earlier time
	next := frozenPoint{version: version, serverTime: serverTime}
	current := c.currentSnapshotFreeze.Load()
	if current != nil {
		next.version = min(current.version, version)
		if current.serverTime.Before(serverTime) {
			next.serverTime = current.serverTime
		}

		// already held at least as far back
		if next.equal(*current) {
			return nil
		}
	}

	setFunc := func(current Locker) (*Locker, error) {
		if current.Maintenance != nil && current.Maintenance.Type == CompactionMaintenance {
			return nil, ErrCompactionRunning
		}

		if current.SnapshotFreezes == nil {
			current.SnapshotFreezes = make(map[string]SnapshotFreeze, 1)
		}

		current.SnapshotFreezes[c.id] = SnapshotFreeze{
			Generation: uuid.NewString(),
			Version:    next.version,
			ServerTime: next.serverTime,
		}
		return &current, nil
	}
	if _, err := c.setLocker(ctx, setFunc); err != nil {
		return fmt.Errorf("updating snapshot freeze: %w", err)
	}

	c.UpdateSnapshotFreeze(next.version, next.serverTime)
	return nil
}

// UpdateSnapshotFreeze sets the lowest version and the earliest server time of the freezes held by the instance,
// the scheduler writes it to the locker in the background
func (c *Client) UpdateSnapshotFreeze(version uint64, serverTime time.Time) {
	next := frozenPoint{version: version, serverTime: serverTime}
	old := c.currentSnapshotFreeze.Swap(&next)
	c.needsCleanup.Store(true)

	if old != nil && old.equal(next) {
		return
	}

	c.requestRefresh()
}

func (c *Client) RemoveSnapshotFreeze() {
	if c.currentSnapshotFreeze.Swap(nil) == nil {
		return
	}

	c.requestRefresh()
}
