package maintenance

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/0xB1a60/morodb/internal/locker"
)

type SchedulerConfig struct {
	Compaction CompactionConfig

	CompactionInterval time.Duration
	// GarbageCollectionInterval is the longest time between two garbage collections, as one also runs after every
	// compaction that was not skipped
	GarbageCollectionInterval time.Duration
}

// Scheduler runs the compaction, the garbage collection and the locker sanitization in the background.
type Scheduler struct {
	client       *Client
	lockerClient *locker.Client

	cfg SchedulerConfig

	cancelFunc context.CancelFunc
	wg         sync.WaitGroup
}

func NewScheduler(client *Client, lockerClient *locker.Client, cfg SchedulerConfig) *Scheduler {
	ctx, cancelFunc := context.WithCancel(context.Background())

	s := &Scheduler{
		client:       client,
		lockerClient: lockerClient,
		cfg:          cfg,
		cancelFunc:   cancelFunc,
	}

	s.wg.Go(func() {
		s.runMaintenance(ctx)
	})
	// on its own, as it removes the stale maintenance lock that holds back the other operations
	s.wg.Go(func() {
		s.runLockerSanitization(ctx)
	})
	return s
}

// Close cancels the running operations and waits for them to stop.
func (s *Scheduler) Close() {
	s.cancelFunc()
	s.wg.Wait()
}

func (s *Scheduler) runMaintenance(ctx context.Context) {
	compactionTicker := time.NewTicker(s.cfg.CompactionInterval)
	defer compactionTicker.Stop()

	garbageCollectionTicker := time.NewTicker(s.cfg.GarbageCollectionInterval)
	defer garbageCollectionTicker.Stop()

	for {
		select {
		case <-compactionTicker.C:
			if !s.compact(ctx) {
				continue
			}
			compactionTicker.Reset(s.cfg.CompactionInterval)
			garbageCollectionTicker.Reset(s.cfg.GarbageCollectionInterval)
			s.collectGarbage(ctx)
		case <-garbageCollectionTicker.C:
			compactionTicker.Reset(s.cfg.CompactionInterval)
			s.collectGarbage(ctx)
		case <-ctx.Done():
			return
		}
	}
}

// compact reports whether a compaction was made
func (s *Scheduler) compact(ctx context.Context) bool {
	slog.DebugContext(ctx, "starting compaction")

	res, err := s.client.Compact(ctx, s.cfg.Compaction)
	if err != nil {
		logMaintenanceErr(ctx, "err compacting", err)
		return false
	}

	slog.DebugContext(ctx, "completed compaction",
		"skipped", res.Skipped,
		"block", res.BlockCount,
		"log", res.LogCount)
	return !res.Skipped
}

func (s *Scheduler) collectGarbage(ctx context.Context) {
	slog.DebugContext(ctx, "starting garbage collection")

	res, err := s.client.GarbageCollect(ctx, false)
	if err != nil {
		logMaintenanceErr(ctx, "err collecting garbage", err)
		return
	}

	slog.DebugContext(ctx, "completed garbage collection",
		"skipped", res.Skipped,
		"block", res.BlockCount,
		"log", res.LogCount)
}

func logMaintenanceErr(ctx context.Context, msg string, err error) {
	// closing, the error is caused by it
	if ctx.Err() != nil {
		return
	}

	// expected when several instances have the maintenance enabled
	if errors.Is(err, locker.ErrMaintenanceAlreadyRunning) {
		slog.DebugContext(ctx, "another maintenance is running, skipping")
		return
	}

	slog.ErrorContext(ctx, msg,
		"err", err)
}

func (s *Scheduler) runLockerSanitization(ctx context.Context) {
	for {
		res, err := s.lockerClient.Sanitize(ctx)
		if err != nil {
			// closing, the error is caused by it
			if ctx.Err() != nil {
				return
			}

			slog.ErrorContext(ctx, "err sanitizing locker",
				"err", err)

			// do not hammer the object storage while it is failing
			const failedSanitizationDelay = 10 * time.Second
			if !waitOr(ctx, failedSanitizationDelay) {
				return
			}
			continue
		}

		slog.DebugContext(ctx, "completed locker sanitization",
			"skipped", res.Skipped,
			"maintenance", res.Maintenance,
			"watchers", res.Watchers,
			"snapshotFreezes", res.SnapshotFreezes)

		const skippedSanitizationDelay = 5 * time.Minute
		if res.Skipped && !waitOr(ctx, skippedSanitizationDelay) {
			return
		}
	}
}

// waitOr reports whether it waited for all of d, and not until ctx was done
func waitOr(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}
