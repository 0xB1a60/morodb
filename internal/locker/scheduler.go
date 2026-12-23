package locker

import (
	"log"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/0xB1a60/morodb/pkg/stopchctx"
)

func (c *Client) schedule() {
	go func() {
		defer close(c.done)

		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()

		for {
			select {
			case <-c.stopCh:
				return
			case <-c.invokeCh:
				c.heartbeat(true)
			case <-ticker.C:
				c.heartbeat(false)
			}
		}
	}()
}

func (c *Client) requestRefresh() {
	select {
	case c.invokeCh <- struct{}{}:
	default:
	}
}

// heartbeat renews the generations of the entries of the instance, so Sanitize does not sweep them, and writes the
// watcher and snapshot freeze it holds in memory to the locker. A forced heartbeat writes even when nothing is held,
// to remove the entries that were just released.
func (c *Client) heartbeat(force bool) {
	currentWatcherVersion := c.currentWatcherVersion.Load()
	currentSnapshotFreeze := c.currentSnapshotFreeze.Load()
	stopMaintenanceFunc := c.stopMaintenanceFunc.Load()

	if !force && currentWatcherVersion == 0 &&
		currentSnapshotFreeze == nil && stopMaintenanceFunc == nil {
		return
	}

	setFunc := func(current Locker) (*Locker, error) {
		if current.Maintenance != nil && current.Maintenance.OwnedBy == c.id {
			current.Maintenance.Generation = uuid.NewString()
		}

		if currentWatcherVersion != 0 {
			if current.Watchers == nil {
				current.Watchers = make(map[string]Watcher, 1)
			}

			if _, ok := current.Watchers[c.id]; !ok && c.watcherWritten {
				log.Panicf("BUG: watcher not registered: %s", c.id)
			}

			current.Watchers[c.id] = Watcher{
				Generation: uuid.NewString(),
				Version:    currentWatcherVersion,
			}
		} else {
			delete(current.Watchers, c.id)
		}

		if currentSnapshotFreeze != nil {
			if current.SnapshotFreezes == nil {
				current.SnapshotFreezes = make(map[string]SnapshotFreeze, 1)
			}

			if _, ok := current.SnapshotFreezes[c.id]; !ok && c.snapshotFreezeWritten {
				log.Panicf("BUG: snapshot freeze not registered: %s", c.id)
			}

			current.SnapshotFreezes[c.id] = SnapshotFreeze{
				Generation: uuid.NewString(),
				Version:    currentSnapshotFreeze.version,
				ServerTime: currentSnapshotFreeze.serverTime,
			}
		} else {
			delete(current.SnapshotFreezes, c.id)
		}

		return &current, nil
	}

	ctx, cancelFunc := stopchctx.For(c.stopCh)
	defer cancelFunc()

	if _, err := c.setLocker(ctx, setFunc); err != nil {
		slog.ErrorContext(ctx, "failed to set locker",
			"err", err)
		// without a renewed generation Sanitize may sweep the maintenance lock and let another instance start one,
		// so the maintenance stops rather than run unprotected
		if stopMaintenanceFunc != nil {
			(*stopMaintenanceFunc)()
		}
		return
	}

	// marked only once the write succeeded: setFunc is re-run when the write loses an ETag race,
	// and the retry must not expect an entry that was never written
	c.watcherWritten = currentWatcherVersion != 0
	c.snapshotFreezeWritten = currentSnapshotFreeze != nil

	c.metrics.setWatcherVersion(int64(currentWatcherVersion))
	var snapshotFreezeVersion uint64
	if currentSnapshotFreeze != nil {
		snapshotFreezeVersion = currentSnapshotFreeze.version
	}
	c.metrics.setSnapshotFreezeVersion(int64(snapshotFreezeVersion))
}
