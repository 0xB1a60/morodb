package morodb

import (
	"context"
	"fmt"
	"iter"
	"log/slog"
	"time"

	"github.com/samber/lo"
	"github.com/tidwall/gjson"

	"github.com/0xB1a60/morodb/internal/mergeiter"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/internal/vectorsearch"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type ListKVOption func(*ListKVConfig)

func WithListKVStartKey(startKey string) ListKVOption {
	return func(o *ListKVConfig) {
		o.StartKey = &startKey
	}
}

func WithListKVValueFilter(valueFilter jqf.Filter) ListKVOption {
	return func(o *ListKVConfig) {
		o.ValueFilter = &valueFilter
	}
}

func WithListKVSnapshot(snapshot types.SnapshotRead) ListKVOption {
	return func(o *ListKVConfig) {
		o.Snapshot = &snapshot
	}
}

type ListKVConfig struct {
	StartKey    *string
	ValueFilter *jqf.Filter

	Snapshot *types.SnapshotRead
}

func (d *DatabaseImpl) ListKVs(ctx context.Context, keyspace string, opts ...ListKVOption) iter.Seq2[*types.KV, error] {
	if d.isClosed() {
		return errSeq(userErr(ErrClosed))
	}
	cfg := primitive.OptsToCfg[ListKVConfig](opts...)

	if err := types.ValidateKeyspace(keyspace); err != nil {
		return errSeq(userErr(err))
	}

	if cfg.StartKey != nil {
		if err := types.ValidateKey(*cfg.StartKey); err != nil {
			return errSeq(userErr(err))
		}
	}

	if cfg.Snapshot != nil {
		if err := cfg.Snapshot.Validate(); err != nil {
			return errSeq(userErr(err))
		}
	}

	return func(yield func(*types.KV, error) bool) {
		innerCtx, span := d.tracer.Start(ctx, "ListKVs")
		defer span.End()

		d.inflightCounter.Add(1)
		defer d.inflightCounter.Add(-1)

		// closed after the call, but before the iteration
		if d.isClosed() {
			yield(nil, userErr(ErrClosed))
			return
		}

		sm, err := d.changelogClient.Sync()
		if err != nil {
			yield(nil, primitive.ReportSpan(span, err))
			return
		}

		// a compaction could have gone past the snapshot after it was created, then the blocks contain versions after it
		if cfg.Snapshot != nil {
			if err = validateSnapshotRead(sm, *cfg.Snapshot, d.objectStorageClient.ServerTime()); err != nil {
				yield(nil, err)
				return
			}
		}

		readBlocks, releaseBlocks, err := d.blockClient.ReadBlocks(innerCtx, sm, keyspace)
		if err != nil {
			yield(nil, primitive.ReportSpan(span,
				fmt.Errorf("reading blocks: %w", err)))
			return
		}
		defer releaseBlocks()

		var removeVersionFunc func()
		var maxVersion *uint64
		if cfg.Snapshot != nil {
			maxVersion = new(cfg.Snapshot.Version())
			removeVersionFunc = d.vtrackerClient.Add(cfg.Snapshot.Version())
		} else {
			removeVersionFunc = d.vtrackerClient.Add(sm.Version)
		}
		defer removeVersionFunc()

		var serverTime time.Time
		if cfg.Snapshot == nil {
			serverTime = d.objectStorageClient.ServerTime()
		} else {
			serverTime = cfg.Snapshot.ServerTime()
		}
		evalCtx := jqf.EvalContext{
			Now: serverTime,
		}

		opts := mergeiter.Options{
			Keyspace:   keyspace,
			StartKey:   cfg.StartKey,
			MaxVersion: maxVersion,
			ServerTime: serverTime,
		}

		if cfg.ValueFilter != nil {
			compiledValueFilter := jqf.Compile(*cfg.ValueFilter)
			opts.VectorPaths = lo.Uniq(lo.Map(compiledValueFilter.VectorConditions(), func(condition jqf.VectorCondition, _ int) string {
				return condition.Path
			}))
			opts.RequiredVectors = compiledValueFilter.RequiredVectors()
			opts.ValueFilter = func(value []byte, vectors vectorsearch.Document) bool {
				evalCtx.Vectors = vectors
				return compiledValueFilter.Apply(gjson.Parse(primitive.BytesToString(value)), evalCtx)
			}
		}

		mergeIter, err := mergeiter.New(innerCtx, sm, d.changelogClient, readBlocks, opts)
		if err != nil {
			yield(nil, primitive.ReportSpan(span,
				fmt.Errorf("opening merge iterator: %w", err)))
			return
		}
		defer func() {
			if err = mergeIter.Close(); err != nil {
				slog.ErrorContext(innerCtx, "closing merge iterator",
					"err", err)
			}
		}()

		for {
			item, err := mergeIter.Next(innerCtx)

			// no more data
			if item == nil && err == nil {
				return
			}

			// when err is not nil, we stop everything
			if err != nil {
				yield(nil, err)
				return
			}

			if !yield(item, nil) {
				return
			}
		}
	}
}

func errSeq(err error) func(yield func(*types.KV, error) bool) {
	return func(yield func(*types.KV, error) bool) {
		yield(nil, err)
	}
}
