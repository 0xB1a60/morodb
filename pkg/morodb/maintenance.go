package morodb

import (
	"context"
	"errors"

	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func (d *DatabaseImpl) RunCompaction(ctx context.Context, cfg types.CompactionConfig) (*types.CompactionResult, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	const minMinSize = 64 * 1024 * 1024 // 64MB
	if cfg.MinSize < minMinSize {
		return nil, userErrFmt("min size should be at least 64MB")
	}

	const minBlockSize = 128 * 1024 * 1024 // 128MB
	if cfg.BlockSize < minBlockSize {
		return nil, userErrFmt("block size should be at least 128MB")
	}

	res, err := d.maintenanceClient.Compact(ctx, cfg)
	if err != nil {
		return nil, userErrIfAlreadyRunning(err)
	}
	return res, nil
}

func (d *DatabaseImpl) RunGarbageCollection(ctx context.Context) (*types.GarbageCollectionResult, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	res, err := d.maintenanceClient.GarbageCollect(ctx, false)
	if err != nil {
		return nil, userErrIfAlreadyRunning(err)
	}
	return res, nil
}

func (d *DatabaseImpl) RunLockerSanitization(ctx context.Context) (*types.LockerSanitizationResult, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	return d.lockerClient.Sanitize(ctx)
}

// userErrIfAlreadyRunning makes err a user error when another maintenance is already running.
func userErrIfAlreadyRunning(err error) error {
	if errors.Is(err, locker.ErrMaintenanceAlreadyRunning) {
		return userErr(err)
	}
	return err
}
