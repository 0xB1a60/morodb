package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func startMaintenance(ctx context.Context, db morodb.Database, cfg MaintenanceConfig) <-chan struct{} {
	done := make(chan struct{})
	if !cfg.Enabled {
		close(done)
		return done
	}

	go func() {
		defer close(done)
		runMaintenance(ctx, db, cfg)
	}()
	return done
}

func runMaintenance(ctx context.Context, db morodb.Database, cfg MaintenanceConfig) {
	sanitizeDone := make(chan struct{})
	go func() {
		defer close(sanitizeDone)
		runLockerSanitization(ctx, db)
	}()

	blockIntervalTicker := time.NewTicker(cfg.BlockInterval)
	defer blockIntervalTicker.Stop()

	garbageCollectorTicker := time.NewTicker(cfg.GarbageCollectorMaxInterval)
	defer garbageCollectorTicker.Stop()

	for {
		select {
		case <-blockIntervalTicker.C:
			if !compact(ctx, db, cfg) {
				continue
			}
			blockIntervalTicker.Reset(cfg.BlockInterval)
			garbageCollectorTicker.Reset(cfg.GarbageCollectorMaxInterval)
			collectGarbage(ctx, db)
		case <-garbageCollectorTicker.C:
			blockIntervalTicker.Reset(cfg.BlockInterval)
			collectGarbage(ctx, db)
		case <-ctx.Done():
			<-sanitizeDone
			return
		}
	}
}

func compact(ctx context.Context, db morodb.Database, cfg MaintenanceConfig) bool {
	slog.DebugContext(ctx, "starting compaction")

	res, err := db.RunCompaction(ctx, types.CompactionConfig{
		MinSize:   cfg.MinSize,
		BlockSize: cfg.BlockSize,
	})
	if err != nil {
		slog.ErrorContext(ctx, "err compacting",
			"err", err)
		return false
	}

	slog.DebugContext(ctx, "completed compaction",
		"skipped", res.Skipped,
		"block", res.BlockCount,
		"log", res.LogCount)
	return !res.Skipped
}

func collectGarbage(ctx context.Context, db morodb.Database) {
	slog.DebugContext(ctx, "starting garbage collection")

	res, err := db.RunGarbageCollection(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "err collecting garbage",
			"err", err)
		return
	}

	slog.DebugContext(ctx, "completed garbage collection",
		"skipped", res.Skipped,
		"block", res.BlockCount,
		"log", res.LogCount)
}

func runLockerSanitization(ctx context.Context, db morodb.Database) {
	for {
		res, err := db.RunLockerSanitization(ctx)
		if err != nil {
			// shutting down, the error is caused by it
			if ctx.Err() != nil {
				return
			}

			slog.ErrorContext(ctx, "err sanitizing locker",
				"err", err)

			// do not hammer the object storage while it is failing
			const sanitizationRetryDelay = 10 * time.Second
			if !waitOr(ctx, sanitizationRetryDelay) {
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

func waitOr(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}
