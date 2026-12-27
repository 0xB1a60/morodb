package morodb

import (
	"context"
	"errors"
	"fmt"

	"github.com/avast/retry-go/v5"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/batcher"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type SetOption func(*SetConfig)

// WithSetBatch groups the values with those of other concurrent calls into a single write.
// When the same keyspace and key is present multiple times in a batch, only the last one is
// written and the previous ones are dropped, their callers still get a successful result.
func WithSetBatch() SetOption {
	return func(o *SetConfig) {
		o.Batch = true
	}
}

type SetConfig struct {
	Batch bool
}

type SetResult struct {
	Version uint64
}

func (d *DatabaseImpl) SetKVs(ctx context.Context, values []types.KVSet, opts ...SetOption) (*SetResult, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}

	cfg := primitive.OptsToCfg[SetConfig](opts...)

	if err := types.ValidateKVSet(values); err != nil {
		return nil, userErr(err)
	}

	expected := newPreconditions(checksOf(values))
	kvGets := expected.keys()

	if cfg.Batch && len(kvGets) != 0 {
		return nil, userErrFmt("batch does not support values with ExpectedVersion or ExpectedPrecondition")
	}

	ctx, span := d.tracer.Start(ctx, "SetKVs")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	if cfg.Batch {
		batch, err := d.setBatcher.Submit(ctx, values)
		if err != nil {
			if errors.Is(err, batcher.ErrClosed) {
				return nil, userErr(ErrClosed)
			}
			if errors.Is(err, changelog.ErrConflict) {
				return nil, retriesExhaustedErr()
			}
			return nil, primitive.ReportSpan(span,
				fmt.Errorf("submitting batch: %w", err))
		}
		d.changeWatcherClient.NotifyChange()
		return batch, nil
	}

	if len(kvGets) == 0 {
		isFirst := true
		version, err := retry.NewWithData[uint64](d.setRetryOpts...).Do(func() (uint64, error) {
			var compression bool

			// Try an optimistic write first, skipping the sync step. This saves a stat
			// and possibly a list operation. On conflict, fall back to the normal sync path.
			if isFirst && d.changelogClient.CanSkipSync() {
				compression = d.changelogClient.CurrentSettings().Compression
			} else {
				sm, err := d.changelogClient.Sync()
				if err != nil {
					return 0, fmt.Errorf("syncing changelog: %w", err)
				}
				compression = sm.Settings.Compression
			}
			isFirst = false

			version, err := d.changelogClient.Set(ctx, compression, nil,
				values, nil, nil, false)
			if err != nil {
				if errors.Is(err, changelog.ErrConflict) {
					return 0, err
				}
				return 0, retry.Unrecoverable(err)
			}
			return version, nil
		})
		if err != nil {
			if errors.Is(err, changelog.ErrConflict) {
				return nil, retriesExhaustedErr()
			}
			return nil, primitive.ReportSpan(span,
				fmt.Errorf("setting values: %w", err))
		}

		d.changeWatcherClient.NotifyChange()
		return &SetResult{Version: version}, nil
	}

	if err := types.ValidateKeys(kvGets); err != nil {
		return nil, userErr(err)
	}

	version, err := d.setConditionally(ctx, values, expected)
	if err != nil {
		if errors.Is(err, changelog.ErrConflict) {
			return nil, retriesExhaustedErr()
		}
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("setting values: %w", err))
	}

	d.changeWatcherClient.NotifyChange()
	return &SetResult{Version: version}, nil
}

// setConditionally writes the values only if the preconditions hold for the version right before the new one, so
// nothing can be written between the check and the write. Fails with changelog.ErrConflict when retries are exhausted.
func (d *DatabaseImpl) setConditionally(ctx context.Context, values []types.KVSet, expected preconditions) (uint64, error) {
	keys := expected.keys()

	return retry.NewWithData[uint64](d.setRetryOpts...).Do(func() (uint64, error) {
		sm, err := d.changelogClient.Sync()
		if err != nil {
			return 0, fmt.Errorf("syncing changelog: %w", err)
		}

		kvs, err := d.getAt(ctx, keys, sm)
		if err != nil {
			if errors.Is(err, changelog.ErrConflict) {
				return 0, err
			}
			return 0, retry.Unrecoverable(err)
		}

		// detect staleness, before a mismatch is reported because of it
		if d.changelogClient.GetLatestKnownVersion() != sm.Version {
			return 0, changelog.ErrConflict
		}

		if err = expected.check(kvs, jqf.EvalContext{Now: d.objectStorageClient.ServerTime()}); err != nil {
			return 0, retry.Unrecoverable(err)
		}

		version, err := d.changelogClient.Set(ctx, sm.Settings.Compression, &sm.Version,
			values, nil, nil, false)
		if err != nil {
			if errors.Is(err, changelog.ErrConflict) {
				return 0, err
			}
			return 0, retry.Unrecoverable(err)
		}
		return version, nil
	})
}

// CompareAndSetKVs hands the read values to applyFunc out-of-order, unlike GetKVs they are not sorted.
func (d *DatabaseImpl) CompareAndSetKVs(ctx context.Context, keys []types.KVGet, applyFunc func([]types.KV) ([]types.KVCompareAndSet, error)) (*SetResult, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}

	if err := types.ValidateKeys(keys); err != nil {
		return nil, userErr(err)
	}

	ctx, span := d.tracer.Start(ctx, "CompareAndSetKVs")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	version, err := retry.NewWithData[uint64](d.setRetryOpts...).Do(func() (uint64, error) {
		sm, err := d.changelogClient.Sync()
		if err != nil {
			return 0, retry.Unrecoverable(fmt.Errorf("syncing changelog: %w", err))
		}

		kvs, err := d.getAt(ctx, keys, sm)
		if err != nil {
			if errors.Is(err, changelog.ErrConflict) {
				return 0, err
			}
			return 0, retry.Unrecoverable(err)
		}

		kvsCompareAndSet, err := applyFunc(kvs)
		if err != nil {
			return 0, retry.Unrecoverable(err)
		}

		kvsSet := lo.Map(kvsCompareAndSet, func(item types.KVCompareAndSet, _ int) types.KVSet {
			return types.KVSet{
				Keyspace:  item.Keyspace,
				Key:       item.Key,
				Value:     item.Value,
				IsDeleted: item.IsDeleted,
				ExpiresAt: item.ExpiresAt,
			}
		})

		if err = types.ValidateKVSet(kvsSet); err != nil {
			return 0, retry.Unrecoverable(userErrFmt("validating values: %w", err))
		}

		// detect staleness
		if d.changelogClient.GetLatestKnownVersion() != sm.Version {
			return 0, changelog.ErrConflict
		}

		version, err := d.changelogClient.Set(ctx, sm.Settings.Compression, &sm.Version,
			kvsSet, nil, nil, false)
		if err != nil {
			if errors.Is(err, changelog.ErrConflict) {
				return 0, err
			}
			return 0, retry.Unrecoverable(err)
		}
		return version, nil
	})
	if err != nil {
		if errors.Is(err, changelog.ErrConflict) {
			return nil, retriesExhaustedErr()
		}
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("setting values: %w", err))
	}

	d.changeWatcherClient.NotifyChange()
	return &SetResult{Version: version}, nil
}

func buildRetryOpts(policy SetRetryConfig) []retry.Option {
	return []retry.Option{
		retry.Attempts(policy.Attempts),
		retry.Delay(policy.Delay),
		retry.MaxDelay(policy.MaxDelay),
		retry.LastErrorOnly(true),
		retry.DelayType(retry.FixedDelay), // predictability
	}
}
