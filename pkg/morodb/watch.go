package morodb

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/internal/changewatcher"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

var ErrCannotKeepUp = changewatcher.ErrCannotKeepUp

type WatchOption func(*WatchConfig)

func WithWatchIncludeInitial() WatchOption {
	return func(o *WatchConfig) {
		o.IncludeInitial = true
	}
}

type WatchConfig struct {
	// IncludeInitial sends the current values of WatchFilter.Keys as the first result, before any change.
	// Missing and expired keys are left out, so the first result can be empty. Its LowVersion and HighVersion
	// are both the version the values were read at, which is also the version the changes start after.
	// Only allowed with WatchFilter.Keys
	IncludeInitial bool
}

func (d *DatabaseImpl) WatchKVs(ctx context.Context, wf types.WatchFilter, opts ...WatchOption) (<-chan types.WatchResult, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}
	cfg := primitive.OptsToCfg[WatchConfig](opts...)

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	if err := wf.Validate(); err != nil {
		return nil, userErr(err)
	}

	if err := cfg.validate(wf); err != nil {
		return nil, userErr(err)
	}

	sm, err := d.changelogClient.Sync()
	if err != nil {
		return nil, fmt.Errorf("syncing changelog: %w", err)
	}

	// the changes after this version could still have to be read when the watch is added
	releaseVersion := d.vtrackerClient.Add(sm.Version)
	defer releaseVersion()

	start := changewatcher.Start{
		Version: sm.Version,
		Time:    d.objectStorageClient.ServerTime(),
	}

	switch {
	case cfg.IncludeInitial:
		kvs, getErr := d.getAt(ctx, wf.Keys, sm)
		if getErr != nil {
			return nil, fmt.Errorf("reading initial values: %w", getErr)
		}

		slices.SortFunc(kvs, func(a, b types.KV) int {
			return cmp.Or(strings.Compare(a.Keyspace, b.Keyspace), strings.Compare(a.Key, b.Key))
		})

		start.Initial = &types.WatchResult{
			Values: lo.Map(kvs, func(kv types.KV, _ int) types.WatchedKV {
				return types.WatchedKV{
					Keyspace:  kv.Keyspace,
					Key:       kv.Key,
					Version:   kv.Version,
					Value:     kv.Value,
					ExpiresAt: kv.ExpiresAt,
				}
			}),
			LowVersion:  sm.Version,
			HighVersion: sm.Version,
		}

		for _, kv := range kvs {
			addExpiry(&start, kv.Keyspace, kv.Key, kv.Version, kv.ExpiresAt)
		}
	case len(wf.Keys) != 0:
		// the keys that already exist can expire without being changed
		kvs, existErr := d.existAt(ctx, wf.Keys, sm)
		if existErr != nil {
			return nil, fmt.Errorf("reading expire times: %w", existErr)
		}

		for _, kv := range kvs {
			addExpiry(&start, kv.Keyspace, kv.Key, kv.Version, kv.ExpiresAt)
		}
	}

	ch, err := d.changeWatcherClient.Add(ctx, wf, start)
	if err != nil {
		return nil, fmt.Errorf("adding watch: %w", err)
	}
	return ch, nil
}

func addExpiry(start *changewatcher.Start, keyspace string, key string, version uint64, expiresAt *time.Time) {
	if expiresAt == nil {
		return
	}

	if start.Expiries == nil {
		start.Expiries = make(map[types.KVGet]changewatcher.Expiry)
	}
	start.Expiries[types.KVGet{Keyspace: keyspace, Key: key}] = changewatcher.Expiry{
		Version: version,
		At:      expiresAt.Unix(),
	}
}

func (c *WatchConfig) validate(wf types.WatchFilter) error {
	if !c.IncludeInitial {
		return nil
	}

	if wf.Keyspace != nil {
		return fmt.Errorf("initial values cannot be combined with the keyspace filter")
	}

	if wf.ValueFilter != nil {
		return fmt.Errorf("initial values cannot be combined with the value filter")
	}

	if len(wf.Keys) == 0 {
		return fmt.Errorf("initial values require keys")
	}
	return nil
}
