package morodb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

var ErrSnapshotTooOld = fmt.Errorf("snapshot is too old")

// NewSnapshot returns a snapshot of the current state. Nothing is held for it, so it becomes too old once a compaction
// runs after it was created, FreezeSnapshot prevents that.
func (d *DatabaseImpl) NewSnapshot(ctx context.Context) (*types.SnapshotRead, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}

	_, span := d.tracer.Start(ctx, "NewSnapshot")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	sm, err := d.changelogClient.Sync()
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("syncing changelog: %w", err))
	}
	return new(types.NewSnapshotRead(sm.Version, d.objectStorageClient.ServerTime())), nil
}

// FreezeSnapshot holds the compaction back, so that the snapshot stays valid. The freeze expires when it is not
// extended, which only another call does. It is held by this instance, until it expires or RemoveSnapshotFreeze is
// called on it. A snapshot that a compaction already went past fails with ErrSnapshotTooOld.
func (d *DatabaseImpl) FreezeSnapshot(ctx context.Context, s types.SnapshotRead) error {
	if d.isClosed() {
		return userErr(ErrClosed)
	}

	if err := s.Validate(); err != nil {
		return userErr(err)
	}

	ctx, span := d.tracer.Start(ctx, "FreezeSnapshot")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	acquired, err := d.snapshotFreezerClient.Freeze(ctx, s)
	if err != nil {
		if errors.Is(err, locker.ErrCompactionRunning) {
			return userErrFmt("freezing snapshot: %w", err)
		}
		return primitive.ReportSpan(span,
			fmt.Errorf("freezing snapshot: %w", err))
	}

	// checked only after the freeze is held, as a compaction could otherwise go past the snapshot in between
	if err = d.validateFrozenSnapshot(s); err != nil {
		if acquired {
			// not found when it was removed in the meantime
			_ = d.snapshotFreezerClient.Remove(s.Id())
		}

		if isUserErr(err) {
			return err
		}
		return primitive.ReportSpan(span, err)
	}
	return nil
}

func (d *DatabaseImpl) validateFrozenSnapshot(s types.SnapshotRead) error {
	sm, err := d.changelogClient.Sync()
	if err != nil {
		return fmt.Errorf("syncing changelog: %w", err)
	}
	return validateSnapshotRead(sm, s, d.objectStorageClient.ServerTime())
}

// RemoveSnapshotFreeze releases the freeze on this instance, the other instances the snapshot was frozen on hold it
// until it expires. All copies of a snapshot share its freeze.
func (d *DatabaseImpl) RemoveSnapshotFreeze(_ context.Context, s types.SnapshotRead) error {
	if d.isClosed() {
		return userErr(ErrClosed)
	}

	if err := s.Validate(); err != nil {
		return userErr(err)
	}

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	if err := d.snapshotFreezerClient.Remove(s.Id()); err != nil {
		return userErr(err)
	}
	return nil
}

// validateSnapshotRead checks the snapshot against the synced metadata and the current server time,
// a read must call it with its own metadata, as a compaction can go past the snapshot after it was created
func validateSnapshotRead(sm changelog.StorageMetadata, s types.SnapshotRead, currentServerTime time.Time) error {
	if s.Version() > sm.Version {
		return userErrFmt("snapshot version is too far advanced, allowed: %d got: %d", sm.Version, s.Version())
	}

	if s.ServerTime().After(currentServerTime) {
		return userErrFmt("snapshot server time is in the future, current: %s got: %s", currentServerTime, s.ServerTime())
	}

	if s.Version() < sm.LowVersion {
		return userErrFmt("%w, version allowed from: %d got: %d", ErrSnapshotTooOld, sm.LowVersion, s.Version())
	}

	// the last compaction removed the keys that expired before its cutoff, a snapshot from before it may still see some,
	// a snapshot freeze moves the cutoff back to its own server time
	if sm.ExpiredBefore != nil && s.ServerTime().Before(*sm.ExpiredBefore) {
		return userErrFmt("%w, a compaction removed keys it can still see, server time allowed from: %s got: %s",
			ErrSnapshotTooOld, *sm.ExpiredBefore, s.ServerTime())
	}
	return nil
}
