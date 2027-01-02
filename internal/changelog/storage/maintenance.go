package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/stopchctx"
)

func (s *Storage) Optimize(ctx context.Context, lowestVersion uint64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if err := s.deleteBefore(ctx, lowestVersion); err != nil {
		return err
	}

	if _, err := s.db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return fmt.Errorf("vacuuming log: %w", err)
	}

	freelistCountRow := s.db.QueryRowContext(ctx, `PRAGMA freelist_count`)

	var freelistCount int64
	if err := freelistCountRow.Scan(&freelistCount); err != nil {
		return fmt.Errorf("scanning freelist count: %w", err)
	}

	pageCountRow := s.db.QueryRowContext(ctx, "PRAGMA page_count")

	var pageCount int64
	if err := pageCountRow.Scan(&pageCount); err != nil {
		return fmt.Errorf("scanning page count: %w", err)
	}

	// share of free pages above which the space is worth reclaiming with a full vacuum
	const vacuumFreePagesShare = 0.3
	if percentage := float64(freelistCount) / float64(pageCount); percentage > vacuumFreePagesShare {
		slog.DebugContext(ctx, "running vacuum to reclaim space",
			"freelist_count", freelistCount,
			"page_count", pageCount,
			"percentage", percentage)
		if _, err := s.db.ExecContext(ctx, "VACUUM"); err != nil {
			return fmt.Errorf("vacuuming log: %w", err)
		}
	}
	return nil
}

func (s *Storage) execLocked(ctx context.Context, query string, args ...any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	_, err := s.db.ExecContext(ctx, query, args...)
	return err
}

// deleteBefore removes the changes with their vectors, and the write timestamps older than version, the caller holds writeMu
func (s *Storage) deleteBefore(ctx context.Context, version uint64) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM kvs where version < ?", version); err != nil {
		return fmt.Errorf("deleting old kvs: %w", err)
	}

	// after the kvs, as a document must not be read without its vectors
	if _, err := s.db.ExecContext(ctx, "DELETE FROM vectors WHERE version < ?", version); err != nil {
		return fmt.Errorf("deleting old vectors: %w", err)
	}

	if _, err := s.db.ExecContext(ctx, "DELETE FROM write_timestamps where version < ?", version); err != nil {
		return fmt.Errorf("deleting old write_timestamps: %w", err)
	}
	return nil
}

func (s *Storage) schedulePeriodicMaintenance(interval time.Duration) {
	defer close(s.done)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			if err := s.runPeriodicMaintenance(); err != nil {
				if errors.Is(err, context.Canceled) {
					return // only Close cancels the maintenance
				}
				slog.Error("err running periodic maintenance",
					"err", err)
			}
		}
	}
}

func (s *Storage) runPeriodicMaintenance() error {
	ctx, cancelFunc := stopchctx.For(s.stopCh)
	defer cancelFunc()

	ctx, span := s.tracer.Start(ctx, "RunPeriodicMaintenance")
	defer span.End()

	var integrityStatus string
	if err := s.db.QueryRowContext(ctx, "PRAGMA integrity_check(1);").Scan(&integrityStatus); err != nil {
		if errors.Is(err, context.Canceled) {
			return primitive.ReportSpan(span,
				fmt.Errorf("checking integrity: %w", err))
		}
		// better to crash and burn then to continue in corrupted state
		log.Panicf("BUG: database is corrupted: %v", err)
	}

	if integrityStatus != extendedsqlite.IntegrityCheckOk {
		log.Panicf("BUG: database failed integrity_check: %s", integrityStatus)
	}

	lowestAvailableVersion, err := s.lowestAvailableVersion(ctx)
	if err != nil {
		return primitive.ReportSpan(span, err)
	}

	slog.DebugContext(ctx, "performing periodic maintenance",
		"low_version", lowestAvailableVersion)
	defer func() {
		slog.DebugContext(ctx, "performed periodic maintenance")
	}()

	span.SetAttributes(
		attribute.Int64("low_version", int64(lowestAvailableVersion)))

	s.writeMu.Lock()
	err = s.deleteBefore(ctx, lowestAvailableVersion)
	s.writeMu.Unlock()

	if err != nil {
		return primitive.ReportSpan(span, err)
	}

	if err = s.execLocked(ctx, `PRAGMA wal_checkpoint(PASSIVE)`); err != nil {
		return primitive.ReportSpan(span,
			fmt.Errorf("checkpointing wal: %w", err))
	}

	var pages int64
	if err = s.db.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&pages); err != nil {
		return primitive.ReportSpan(span,
			fmt.Errorf("scanning free list: %w", err))
	}

	if pages == 0 {
		if err = s.execLocked(ctx, `PRAGMA OPTIMIZE`); err != nil {
			return primitive.ReportSpan(span,
				fmt.Errorf("optimizing: %w", err))
		}
		return nil
	}

	const bigCleanupPagesThreshold = 1_000

	// clean only part of the pages so we do not lock for too long
	pagesToClean := pages / 5
	if pages <= bigCleanupPagesThreshold {
		pagesToClean = pages
	}

	span.SetAttributes(
		attribute.Int64("total_pages", pages),
		attribute.Int64("cleaning_pages", pagesToClean),
	)

	s.writeMu.Lock()

	// incremental_vacuum does not support prepared arguments (?)
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf("PRAGMA incremental_vacuum(%d)", pagesToClean))
	if err != nil {
		s.writeMu.Unlock()
		return primitive.ReportSpan(span,
			fmt.Errorf("running incremental_vacuum: %w", err))
	}

	var cleaned int64
	for rows.Next() {
		// incremental_vacuum is a step function
		// https://stackoverflow.com/questions/53746807/sqlite-incremental-vacuum-removing-only-one-free-page
		cleaned++
	}
	s.writeMu.Unlock()

	if err = rows.Err(); err != nil {
		return primitive.ReportSpan(span,
			fmt.Errorf("iterating incremental_vacuum: %w", err))
	}

	if err = rows.Close(); err != nil {
		return primitive.ReportSpan(span,
			fmt.Errorf("cleaning incremental_vacuum: %w", err))
	}

	span.SetAttributes(
		attribute.Int64("cleaned_pages", cleaned),
		attribute.Int64("left_pages", pages-cleaned),
	)

	slog.DebugContext(ctx, "performed cleanup of pages",
		"total", pages,
		"cleaned", cleaned,
		"left", pages-cleaned)

	if err = s.execLocked(ctx, `PRAGMA OPTIMIZE`); err != nil {
		return primitive.ReportSpan(span,
			fmt.Errorf("optimizing: %w", err))
	}
	return nil
}

// lowestAvailableVersion fails only when ctx is cancelled
func (s *Storage) lowestAvailableVersion(ctx context.Context) (uint64, error) {
	row := s.db.QueryRowContext(ctx, `SELECT value from metadata where field = 'low_version'`)

	var lowestAvailableVersion uint64
	if err := row.Scan(&lowestAvailableVersion); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil // fallback
		}
		if errors.Is(err, context.Canceled) {
			return 0, fmt.Errorf("scanning lowest available version: %w", err)
		}
		log.Panicf("BUG: scanning lowest available version: %v", err)
		return 0, nil // not reachable
	}

	versions := s.tracker.GetAll()
	for _, version := range versions {
		lowestAvailableVersion = min(lowestAvailableVersion, version)
	}
	return lowestAvailableVersion, nil
}
