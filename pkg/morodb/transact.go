package morodb

import (
	"bytes"
	"context"
	"errors"

	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type TransactOption func(*TransactConfig)

// WithTransactReturnValues also returns the documents that were written or patched. When one of them has a write
// timestamp or a TTL, this takes one more request to the object storage
func WithTransactReturnValues() TransactOption {
	return func(o *TransactConfig) {
		o.ReturnValues = true
	}
}

type TransactConfig struct {
	ReturnValues bool
}

type TransactResult struct {
	Version uint64

	// Values are the documents as they were stored: those of the writes that are not deletes, then those of the patches.
	// Only with WithTransactReturnValues, and even then empty when the time of the write could not be read: the
	// transaction is stored in that case as well
	Values []types.KV
}

// TransactKVs applies all writes and patches together under one version, only if every check holds. The checks can be
// about any key, also ones that are not written, and see the values from before the transaction. When one does not hold,
// or a patch does not fit the current value, nothing is written, and the error is a PreconditionError with everything
// that failed. There must be at least one check, and at least one write or patch. A key cannot be both written and
// patched. A patched key keeps the expiry it has.
func (d *DatabaseImpl) TransactKVs(ctx context.Context, checks []types.KVCheck, writes []types.KVWrite, patches []types.KVPatchWrite, opts ...TransactOption) (*TransactResult, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}

	cfg := primitive.OptsToCfg[TransactConfig](opts...)

	if err := types.ValidateTransaction(checks, writes, patches); err != nil {
		return nil, userErr(err)
	}

	values := lo.Map(writes, func(item types.KVWrite, _ int) types.KVSet {
		return types.KVSet{
			Keyspace:  item.Keyspace,
			Key:       item.Key,
			Value:     item.Value,
			IsDeleted: item.IsDeleted,
			ExpiresAt: item.ExpiresAt,
		}
	})
	if len(values) != 0 {
		if err := types.ValidateKVSet(values); err != nil {
			return nil, userErr(err)
		}
	}

	parsed, err := parsePatches(lo.Map(patches, func(item types.KVPatchWrite, _ int) types.KVPatch {
		return types.KVPatch{Keyspace: item.Keyspace, Key: item.Key, Ops: item.Ops}
	}))
	if err != nil {
		return nil, userErr(err)
	}

	expected := newPreconditions(checks)
	if err = types.ValidateKeyCount(len(keysToRead(expected, parsed))); err != nil {
		return nil, userErr(err)
	}

	if cfg.ReturnValues {
		// the result must not share memory with the request
		for i := range values {
			values[i].Value = bytes.Clone(values[i].Value)
		}
	}

	ctx, span := d.tracer.Start(ctx, "TransactKVs")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	stored, err := d.setConditionally(ctx, values, parsed, expected)
	if err != nil {
		if errors.Is(err, changelog.ErrConflict) {
			return nil, retriesExhaustedErr()
		}
		return nil, primitive.ReportSpan(span, err)
	}

	d.changeWatcherClient.NotifyChange()

	res := &TransactResult{Version: stored.version}
	if cfg.ReturnValues {
		res.Values = d.storedKVs(ctx, stored)
	}
	return res, nil
}
