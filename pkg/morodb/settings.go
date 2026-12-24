package morodb

import (
	"context"
	"errors"
	"fmt"

	"github.com/avast/retry-go/v5"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/primitive"
)

type SettingsChangeOption func(*settingsChange)

func WithSettingCompression(val bool) SettingsChangeOption {
	return func(o *settingsChange) {
		o.Compression = &val
	}
}

func WithSettingBlockIndex(val bool) SettingsChangeOption {
	return func(o *settingsChange) {
		o.BlockIndex = &val
	}
}

type settingsChange struct {
	Compression *bool
	BlockIndex  *bool
}

type GetSettingsResult struct {
	Compression bool
	BlockIndex  bool

	NextCompression *bool
	NextBlockIndex  *bool
}

func (d *DatabaseImpl) GetSettings(ctx context.Context) (*GetSettingsResult, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}

	_, span := d.tracer.Start(ctx, "GetSettings")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	sm, err := d.changelogClient.Sync()
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("syncing changelog: %w", err))
	}

	return &GetSettingsResult{
		Compression:     sm.Settings.Compression,
		BlockIndex:      sm.Settings.BlockIndex,
		NextCompression: sm.NextSettingsCompression,
		NextBlockIndex:  sm.NextSettingsBlockIndex,
	}, nil
}

type SetSettingsResult struct {
	Version uint64
}

// SetSettings requests a settings change, which is applied by the next compaction.
// Setting a value back to the current one cancels its pending change.
func (d *DatabaseImpl) SetSettings(ctx context.Context, opts ...SettingsChangeOption) (*SetSettingsResult, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}
	change := primitive.OptsToCfg[settingsChange](opts...)

	if change.Compression == nil && change.BlockIndex == nil {
		return nil, userErrFmt("cannot change settings without setting compression or block index")
	}

	ctx, span := d.tracer.Start(ctx, "SetSettings")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	// a compaction applies the pending values it read at its start, a change written while it runs would be swapped
	compactionRunning, err := d.lockerClient.IsCompactionRunning(ctx)
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("checking for a running compaction: %w", err))
	}
	if compactionRunning {
		return nil, userErrFmt("settings cannot be changed while compaction is running")
	}

	version, err := retry.NewWithData[uint64](d.setRetryOpts...).Do(func() (uint64, error) {
		sm, syncErr := d.changelogClient.Sync()
		if syncErr != nil {
			return 0, retry.Unrecoverable(fmt.Errorf("syncing changelog: %w", syncErr))
		}

		// detect staleness
		if d.changelogClient.GetLatestKnownVersion() != sm.Version {
			return 0, changelog.ErrConflict
		}

		// decided on every attempt, as a compaction can apply the pending values in the meantime
		nextSettingsCompression, nextErr := nextSettingChange("compression",
			sm.Settings.Compression, sm.NextSettingsCompression, change.Compression)
		if nextErr != nil {
			return 0, retry.Unrecoverable(nextErr)
		}

		nextSettingsBlockIndex, nextErr := nextSettingChange("block index",
			sm.Settings.BlockIndex, sm.NextSettingsBlockIndex, change.BlockIndex)
		if nextErr != nil {
			return 0, retry.Unrecoverable(nextErr)
		}

		version, setErr := d.changelogClient.Set(ctx, sm.Settings.Compression, &sm.Version,
			nil, &changelog.MetadataChange{
				NextSettingsCompression: nextSettingsCompression,
				NextSettingsBlockIndex:  nextSettingsBlockIndex,
			}, nil, false)
		if setErr != nil {
			if errors.Is(setErr, changelog.ErrConflict) {
				return 0, setErr
			}
			return 0, retry.Unrecoverable(setErr)
		}
		return version, nil
	})
	if err != nil {
		if errors.Is(err, changelog.ErrConflict) {
			return nil, retriesExhaustedErr()
		}
		if isUserErr(err) {
			return nil, err
		}
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("writing settings change: %w", err))
	}
	return &SetSettingsResult{
		Version: version,
	}, nil
}

// nextSettingChange returns how the pending value has to change to reach the desired one,
// nil when the setting is not part of the request.
func nextSettingChange(name string, current bool, next *bool, desired *bool) (*changelog.BoolChange, error) {
	if desired == nil {
		return nil, nil
	}

	if next != nil && *next == *desired {
		return nil, userErrFmt("next %s is already at desired value: %t", name, *desired)
	}

	if current == *desired {
		if next == nil {
			return nil, userErrFmt("%s is already at desired value: %t", name, current)
		}
		// back to the current value, drop the pending change
		return &changelog.BoolChange{}, nil
	}
	return &changelog.BoolChange{Value: desired}, nil
}
