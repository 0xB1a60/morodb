package morodb

import (
	"context"
	"errors"
	"fmt"
	"slices"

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

	if err := types.ValidateKeyCount(len(kvGets)); err != nil {
		return nil, userErr(err)
	}

	stored, err := d.setConditionally(ctx, values, nil, expected)
	if err != nil {
		if errors.Is(err, changelog.ErrConflict) {
			return nil, retriesExhaustedErr()
		}
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("setting values: %w", err))
	}

	d.changeWatcherClient.NotifyChange()
	return &SetResult{Version: stored.version}, nil
}

// storedSet is what a write has stored
type storedSet struct {
	version uint64
	values  []types.KVSet
}

// keysToRead returns the keys of the preconditions and of the patches, each of them once
func keysToRead(expected preconditions, patches []patch) []types.KVGet {
	keys := expected.keys()
	if len(patches) == 0 {
		return keys
	}

	for _, p := range patches {
		keys = append(keys, p.key())
	}
	return lo.Uniq(keys)
}

// setConditionally writes the values and the results of the patches, only if the preconditions hold for the version
// right before the new one. The patches are applied to that version as well, so nothing can be written between the read
// and the write. Fails with changelog.ErrConflict when retries are exhausted.
func (d *DatabaseImpl) setConditionally(ctx context.Context, values []types.KVSet, patches []patch, expected preconditions) (*storedSet, error) {
	keys := keysToRead(expected, patches)

	// a patch keeps the vectors it does not touch
	needVectors := len(patches) != 0 || expected.needVectors()

	valuesSize := 0
	for _, value := range values {
		valuesSize += len(value.Keyspace) + len(value.Key) + len(value.Value)
	}

	return retry.NewWithData[*storedSet](d.setRetryOpts...).Do(func() (*storedSet, error) {
		sm, err := d.changelogClient.Sync()
		if err != nil {
			return nil, fmt.Errorf("syncing changelog: %w", err)
		}

		var kvs []types.KV
		var vectors vectorsByKey
		if needVectors {
			kvs, vectors, err = d.getWithVectorsAt(ctx, keys, sm)
		} else {
			kvs, err = d.getAt(ctx, keys, sm)
		}
		if err != nil {
			if errors.Is(err, changelog.ErrConflict) {
				return nil, err
			}
			return nil, retry.Unrecoverable(err)
		}

		// detect staleness, before a mismatch is reported because of it
		if d.changelogClient.GetLatestKnownVersion() != sm.Version {
			return nil, changelog.ErrConflict
		}

		if err = expected.check(kvs, vectors, jqf.EvalContext{Now: d.objectStorageClient.ServerTime()}); err != nil {
			return nil, retry.Unrecoverable(err)
		}

		// built again by every attempt, as the current values can be different
		changes := values
		if len(patches) != 0 {
			patched, patchErr := applyPatches(ctx, patches, kvs, vectors, valuesSize)
			if patchErr != nil {
				return nil, retry.Unrecoverable(patchErr)
			}
			changes = slices.Concat(values, patched)
		}

		version, err := d.changelogClient.Set(ctx, sm.Settings.Compression, &sm.Version,
			changes, nil, nil, false)
		if err != nil {
			if errors.Is(err, changelog.ErrConflict) {
				return nil, err
			}
			return nil, retry.Unrecoverable(err)
		}
		return &storedSet{version: version, values: changes}, nil
	})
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
