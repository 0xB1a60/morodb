package locker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/primitive"
)

type SanitizationResult struct {
	Skipped bool

	Maintenance     bool
	Watchers        uint64
	SnapshotFreezes uint64
}

type markedForSanitization struct {
	maintenanceGeneration *string

	// key -> generation
	watchers map[string]string

	snapshotFreezes map[string]string
}

// Sanitize removes the entries left behind by instances that are gone. It marks the generation of every entry, waits,
// and sweeps the entries whose generation did not change in between, as a live instance renews its own on every
// heartbeat.
func (c *Client) Sanitize(ctx context.Context) (*SanitizationResult, error) {
	marked, err := c.markSanitize(ctx)
	if err != nil {
		return nil, fmt.Errorf("marking: %w", err)
	}

	if marked.maintenanceGeneration == nil && len(marked.watchers) == 0 && len(marked.snapshotFreezes) == 0 {
		return &SanitizationResult{
			Skipped: true,
		}, nil
	}

	// far longer than the one minute heartbeat interval, so a live instance renews its entries even after a few
	// failed heartbeats
	const sweepDelay = 15 * time.Minute
	select {
	case <-time.After(sweepDelay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	res, err := c.sweepSanitize(ctx, *marked)
	if err != nil {
		return nil, fmt.Errorf("sweeping: %w", err)
	}
	return res, nil
}

func (c *Client) markSanitize(ctx context.Context) (*markedForSanitization, error) {
	ctx, span := c.tracer.Start(ctx, "MarkSanitize")
	defer span.End()

	currentLocker, _, err := c.fetchLocker(ctx)
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("fetching locker: %w", err))
	}

	var maintenanceGeneration *string
	if currentLocker.Maintenance != nil {
		maintenanceGeneration = &currentLocker.Maintenance.Generation
	}

	return &markedForSanitization{
		maintenanceGeneration: maintenanceGeneration,
		watchers: lo.MapValues(currentLocker.Watchers, func(value Watcher, _ string) string {
			return value.Generation
		}),
		snapshotFreezes: lo.MapValues(currentLocker.SnapshotFreezes, func(value SnapshotFreeze, _ string) string {
			return value.Generation
		}),
	}, nil
}

func (c *Client) sweepSanitize(ctx context.Context, previous markedForSanitization) (*SanitizationResult, error) {
	ctx, span := c.tracer.Start(ctx, "SweepSanitize")
	defer span.End()

	currentLocker, etag, err := c.fetchLocker(ctx)
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("fetching locker: %w", err))
	}

	maintenanceRemoved := false
	newLocker := *currentLocker
	if previous.maintenanceGeneration != nil && currentLocker.Maintenance != nil && *previous.maintenanceGeneration == currentLocker.Maintenance.Generation {
		newLocker.Maintenance = nil
		maintenanceRemoved = true
	}

	watchersRemoved := uint64(0)
	for key, watcherGeneration := range previous.watchers {
		watcher, ok := newLocker.Watchers[key]
		if ok && watcher.Generation == watcherGeneration {
			delete(newLocker.Watchers, key)
			watchersRemoved++
		}
	}

	snapshotFreezesRemoved := uint64(0)
	for key, snapshotFreezesGeneration := range previous.snapshotFreezes {
		snapshotFreeze, ok := newLocker.SnapshotFreezes[key]
		if ok && snapshotFreeze.Generation == snapshotFreezesGeneration {
			delete(newLocker.SnapshotFreezes, key)
			snapshotFreezesRemoved++
		}
	}

	// not retried through setLocker: a locker changed since the fetch may hold renewed generations, the next
	// Sanitize marks them again
	if err := c.putLocker(ctx, &newLocker, etag); err != nil {
		if errors.Is(err, objectstorage.ErrPreconditionFailed) {
			return &SanitizationResult{
				Skipped: true,
			}, nil
		}
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("updating locker: %w", err))
	}
	return &SanitizationResult{
		Maintenance:     maintenanceRemoved,
		Watchers:        watchersRemoved,
		SnapshotFreezes: snapshotFreezesRemoved,
	}, nil
}
