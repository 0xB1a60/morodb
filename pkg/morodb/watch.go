package morodb

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/internal/changewatcher"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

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

	var initial *types.WatchResult
	switch {
	case cfg.IncludeInitial:
		kvs, err := d.getAt(ctx, wf.Keys, sm)
		if err != nil {
			return nil, fmt.Errorf("reading initial values: %w", err)
		}

		slices.SortFunc(kvs, func(a, b types.KV) int {
			return cmp.Or(strings.Compare(a.Keyspace, b.Keyspace), strings.Compare(a.Key, b.Key))
		})

		initial = &types.WatchResult{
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
		kvs, err := d.existAt(ctx, wf.Keys, sm)
		if err != nil {
			return nil, fmt.Errorf("reading expire times: %w", err)
		}

		for _, kv := range kvs {
			addExpiry(&start, kv.Keyspace, kv.Key, kv.Version, kv.ExpiresAt)
		}
	}

	notifyCh, missed, closeFunc, err := d.changeWatcherClient.Add(ctx, wf, start)
	if err != nil {
		return nil, fmt.Errorf("adding watch: %w", err)
	}

	ch := make(chan types.WatchResult)
	d.watchers.Go(func() {
		defer close(ch)
		defer closeFunc()

		if !d.sendFirstResults(ctx, ch, initial, missed) {
			return
		}
		// not needed anymore, a watch can be open for a long time
		initial, missed = nil, nil

		d.forwardChanges(ctx, ch, notifyCh)
	})
	return ch, nil
}

// sendFirstResults sends the results from before the first change of the watcher, both are optional.
// Not inlined, as its frame would stay on the stack of every watch while it waits for changes
//
//go:noinline
func (d *DatabaseImpl) sendFirstResults(ctx context.Context, ch chan<- types.WatchResult, initial *types.WatchResult, missed *changewatcher.Change) bool {
	if initial != nil && !sendChWithTimeout(ctx, ch, *initial, d.watcherSendTimeout) {
		slog.DebugContext(ctx, "timed out sending initial watch values")
		return false
	}
	return missed == nil || d.sendChange(ctx, ch, missed)
}

func (d *DatabaseImpl) forwardChanges(ctx context.Context, ch chan<- types.WatchResult, notifyCh <-chan changewatcher.Change) {
	for {
		select {
		case <-ctx.Done():
			return
		case change, open := <-notifyCh:
			if !open {
				return
			}

			if d.periodicSyncer != nil {
				d.periodicSyncer.SkipNextSync()
			}

			if !d.sendChange(ctx, ch, &change) {
				return
			}
		}
	}
}

// sendChange is not inlined for the same reason as sendFirstResults
//
//go:noinline
func (d *DatabaseImpl) sendChange(ctx context.Context, ch chan<- types.WatchResult, change *changewatcher.Change) bool {
	sent := sendChWithTimeout(ctx, ch, types.WatchResult{
		Values:      change.Values,
		LowVersion:  change.LowVersion,
		HighVersion: change.HighVersion,
		Err:         change.Err,
	}, d.watcherSendTimeout)
	if !sent {
		slog.DebugContext(ctx, "timed out sending watch result")
	}
	return sent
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

func sendChWithTimeout[T any](ctx context.Context, ch chan<- T, t T, timeout time.Duration) bool {
	select {
	case ch <- t:
		return true
	case <-ctx.Done():
		return false
	case <-time.After(timeout):
		return false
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
