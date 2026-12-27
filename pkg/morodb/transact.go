package morodb

import (
	"context"
	"errors"

	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// TransactKVs applies all writes together under one version, only if every check holds. The checks can be about any
// key, also ones that are not written. When one does not hold nothing is written, and the error is a PreconditionError
// with every check that failed. Both checks and writes must have at least one item.
func (d *DatabaseImpl) TransactKVs(ctx context.Context, checks []types.KVCheck, writes []types.KVWrite) (*SetResult, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}

	if err := types.ValidateTransaction(checks, writes); err != nil {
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
	if err := types.ValidateKVSet(values); err != nil {
		return nil, userErr(err)
	}

	ctx, span := d.tracer.Start(ctx, "TransactKVs")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	version, err := d.setConditionally(ctx, values, newPreconditions(checks))
	if err != nil {
		if errors.Is(err, changelog.ErrConflict) {
			return nil, retriesExhaustedErr()
		}
		return nil, primitive.ReportSpan(span, err)
	}

	d.changeWatcherClient.NotifyChange()
	return &SetResult{Version: version}, nil
}
