package morodb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/internal/snapshot"
)

type SnapshotRead struct {
	MaxVersion uint64
	ServerTime time.Time
}

func (d *DatabaseImpl) NewSnapshotRead(ctx context.Context) (*SnapshotRead, *string, error) {
	if d.isClosed() {
		return nil, nil, userErr(ErrClosed)
	}

	_, span := d.tracer.Start(ctx, "NewSnapshotRead")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	sm, err := d.changelogClient.Sync()
	if err != nil {
		return nil, nil, primitive.ReportSpan(span,
			fmt.Errorf("syncing changelog: %w", err))
	}

	serverTime := d.objectStorageClient.ServerTime()
	return &SnapshotRead{
		MaxVersion: sm.Version,
		ServerTime: serverTime,
	}, new(snapshot.Encode(sm.Version, serverTime)), nil
}

func (d *DatabaseImpl) GetSnapshotRead(ctx context.Context, id string) (*SnapshotRead, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}

	_, span := d.tracer.Start(ctx, "GetSnapshotRead")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	version, serverTime, err := snapshot.Decode(id)
	if err != nil {
		return nil, userErrFmt("decoding snapshot id: %w", err)
	}

	sm, err := d.changelogClient.Sync()
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("syncing changelog: %w", err))
	}

	if err = validateSnapshotRead(sm, version, serverTime, d.objectStorageClient.ServerTime()); err != nil {
		return nil, err
	}

	return &SnapshotRead{
		MaxVersion: version,
		ServerTime: serverTime,
	}, nil
}

// validateSnapshotRead checks the snapshot against the synced metadata and the current server time,
// a read must call it with its own metadata, as a compaction can go past the snapshot after it was validated
func validateSnapshotRead(sm changelog.StorageMetadata, version uint64, serverTime time.Time, currentServerTime time.Time) error {
	if version < sm.LowVersion {
		return userErrFmt("snapshot version is too old, allowed: %d got: %d", sm.LowVersion, version)
	}

	if version > sm.Version {
		return userErrFmt("snapshot version is too far advanced, allowed: %d got: %d", sm.Version, version)
	}

	if serverTime.IsZero() {
		return userErrFmt("server time is zero")
	}

	if _, offset := serverTime.Zone(); serverTime.Location() != time.UTC && offset != 0 {
		return userErrFmt("server time must be in UTC, got: %s", serverTime.Location())
	}

	if serverTime.After(currentServerTime) {
		return userErrFmt("server time is in the future, current: %s got: %s", currentServerTime, serverTime)
	}

	// the last compaction removed the keys that expired before its cutoff, a snapshot from before it may still see some,
	// a snapshot freeze moves the cutoff back to its own server time
	if sm.ExpiredBefore != nil && serverTime.Before(*sm.ExpiredBefore) {
		return userErrFmt("snapshot is too old, a compaction removed keys it can still see, allowed from: %s got: %s",
			*sm.ExpiredBefore, serverTime)
	}
	return nil
}

func (d *DatabaseImpl) NewSnapshotFreeze(ctx context.Context) (*SnapshotRead, *string, error) {
	if d.isClosed() {
		return nil, nil, userErr(ErrClosed)
	}

	ctx, span := d.tracer.Start(ctx, "NewSnapshotFreeze")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	sm, err := d.changelogClient.Sync()
	if err != nil {
		return nil, nil, primitive.ReportSpan(span,
			fmt.Errorf("syncing changelog: %w", err))
	}

	sf, err := d.snapshotFreezerClient.Add(ctx, sm.Version, d.objectStorageClient.ServerTime())
	if err != nil {
		if errors.Is(err, locker.ErrCompactionRunning) {
			return nil, nil, userErrFmt("creating snapshot freeze: %w", err)
		}
		return nil, nil, primitive.ReportSpan(span,
			fmt.Errorf("creating snapshot freeze: %w", err))
	}

	return &SnapshotRead{
		MaxVersion: sf.Version,
		ServerTime: sf.ServerTime,
	}, &sf.Id, nil
}

func (d *DatabaseImpl) GetSnapshotFreeze(ctx context.Context, id string) (*SnapshotRead, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}

	ctx, span := d.tracer.Start(ctx, "GetSnapshotFreeze")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	sr, err := d.GetSnapshotRead(ctx, id)
	if err != nil {
		if isUserErr(err) {
			return nil, err
		}
		return nil, primitive.ReportSpan(span, err)
	}

	if _, err = d.snapshotFreezerClient.GetOrAdd(ctx, id); err != nil {
		if errors.Is(err, locker.ErrCompactionRunning) || errors.Is(err, snapshot.ErrInvalid) {
			return nil, userErrFmt("getting snapshot freeze: %w", err)
		}
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("getting snapshot freeze: %w", err))
	}

	return sr, nil
}

func (d *DatabaseImpl) RemoveSnapshotFreeze(_ context.Context, id string) error {
	if d.isClosed() {
		return userErr(ErrClosed)
	}

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	if err := d.snapshotFreezerClient.Remove(id); err != nil {
		return userErr(err)
	}
	return nil
}
