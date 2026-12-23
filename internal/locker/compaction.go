package locker

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/0xB1a60/morodb/pkg/stopchctx"
)

// IsCompactionRunning reports whether a compaction holds the maintenance lock
func (c *Client) IsCompactionRunning(ctx context.Context) (bool, error) {
	l, _, err := c.fetchLocker(ctx)
	if err != nil {
		return false, fmt.Errorf("fetching locker: %w", err)
	}

	return l.Maintenance != nil && l.Maintenance.Type == CompactionMaintenance, nil
}

func (c *Client) StartMaintenance(ctx context.Context, maintenanceType MaintenanceType) (context.Context, *Locker, func(), error) {
	setFunc := func(current Locker) (*Locker, error) {
		if current.Maintenance != nil {
			return nil, ErrMaintenanceAlreadyRunning
		}

		current.Maintenance = &Maintenance{
			OwnedBy:    c.id,
			Generation: uuid.NewString(),
			Type:       maintenanceType,
		}
		return &current, nil
	}

	newLocker, err := c.setLocker(ctx, setFunc)
	if err != nil {
		return ctx, nil, nil, fmt.Errorf("starting maintenance: %w", err)
	}

	ctx, cancelFunc := context.WithCancel(ctx)
	finishFunc := func() {
		cancelFunc()

		set := func(current Locker) (*Locker, error) {
			current.Maintenance = nil
			return &current, nil
		}

		innerCtx, innerCancelFunc := stopchctx.For(c.stopCh)
		defer innerCancelFunc()

		if _, err := c.setLocker(innerCtx, set); err != nil {
			slog.ErrorContext(innerCtx, "err stopping maintenance",
				"err", err)
		}

		c.stopMaintenanceFunc.Store(nil)
	}

	c.needsCleanup.Store(true)
	c.stopMaintenanceFunc.Store(&finishFunc)

	return ctx, newLocker, finishFunc, nil
}
