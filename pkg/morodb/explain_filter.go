package morodb

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type ExplainFilterOption func(*ExplainFilterConfig)

func WithExplainFilterReVerifyLatest() ExplainFilterOption {
	return func(o *ExplainFilterConfig) {
		o.ReVerifyLatest = true
	}
}

type ExplainFilterConfig struct {
	// ReVerifyLatest re-syncs after fetching to guarantee the returned
	// data reflects the latest state. Without it, data is fetched after
	// a single sync and may be slightly stale.
	// WARNING: if new writes keep arriving while the re-sync runs, the
	// verification may never settle on a stable result. During periods of
	// high write volume this can cause an endless loop (or very long
	// delays).
	ReVerifyLatest bool
}

func (d *DatabaseImpl) ExplainFilterKVs(ctx context.Context, filter jqf.Filter, keys []types.KVGet, opts ...ExplainFilterOption) ([]types.TracedKV, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}
	cfg := primitive.OptsToCfg[ExplainFilterConfig](opts...)

	if err := types.ValidateKeys(keys); err != nil {
		return nil, userErr(err)
	}

	ctx, span := d.tracer.Start(ctx, "ExplainFilterKVs")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	sm, err := d.changelogClient.Sync()
	if err != nil {
		return nil, primitive.ReportSpan(span, err)
	}

	compiledFilter := jqf.Compile(filter)

	var kvs []types.KV
	var vectors vectorsByKey
	if len(compiledFilter.VectorConditions()) != 0 {
		kvs, vectors, err = d.getWithVectorsAt(ctx, keys, sm)
	} else {
		kvs, err = d.getAt(ctx, keys, sm)
	}
	if err != nil {
		return nil, primitive.ReportSpan(span, err)
	}

	if d.changelogClient.GetLatestKnownVersion() != sm.Version {
		return d.ExplainFilterKVs(ctx, filter, keys, opts...)
	}

	if cfg.ReVerifyLatest {
		previousVersion := sm.Version

		sm, err = d.changelogClient.Sync()
		if err != nil {
			return nil, err
		}

		if previousVersion != sm.Version {
			slog.DebugContext(ctx, "while querying version hard changed, retrying",
				"latest", sm.Version,
				"started", previousVersion)
			return d.ExplainFilterKVs(ctx, filter, keys, opts...)
		}
	}

	evalCtx := jqf.EvalContext{
		Now: d.objectStorageClient.ServerTime(),
	}

	tracedKVs := make([]types.TracedKV, 0, len(kvs))
	for _, kv := range kvs {
		evalCtx.Vectors = vectors.of(kv)
		root := gjson.Parse(primitive.BytesToString(kv.Value))
		_, trace := compiledFilter.ApplyExplain(root, evalCtx)
		tracedKVs = append(tracedKVs, types.TracedKV{
			Keyspace:  kv.Keyspace,
			Key:       kv.Key,
			Version:   kv.Version,
			Value:     kv.Value,
			ExpiresAt: kv.ExpiresAt,
			Trace:     trace,
		})
	}

	slices.SortFunc(tracedKVs, func(a, b types.TracedKV) int {
		return cmp.Or(strings.Compare(a.Keyspace, b.Keyspace), strings.Compare(a.Key, b.Key))
	})
	return tracedKVs, nil
}
