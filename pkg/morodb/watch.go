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

type WatchResult[T any] struct {
	// Values are shared by every consumer of the same filter and must be treated as read-only,
	// including each value's bytes and ExpiresAt; copy them before modifying
	Values      []T
	LowVersion  uint64
	HighVersion uint64

	Err error
}

func (d *DatabaseImpl) WatchKVs(ctx context.Context, wf types.WatchFilter, opts ...WatchOption) (<-chan WatchResult[types.WatchedKV], error) {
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

	var initial *WatchResult[types.WatchedKV]
	if cfg.IncludeInitial {
		releaseVersion := d.vtrackerClient.Add(sm.Version)
		defer releaseVersion()

		kvs, err := d.getAt(ctx, wf.Keys, sm)
		if err != nil {
			return nil, fmt.Errorf("reading initial values: %w", err)
		}

		slices.SortFunc(kvs, func(a, b types.KV) int {
			return cmp.Or(strings.Compare(a.Keyspace, b.Keyspace), strings.Compare(a.Key, b.Key))
		})

		initial = &WatchResult[types.WatchedKV]{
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
	}

	notifyCh, closeFunc := d.changeWatcherClient.Add(wf, sm.Version)

	ch := make(chan WatchResult[types.WatchedKV])
	d.watchers.Go(func() {
		defer close(ch)
		defer closeFunc()

		if initial != nil {
			if !sendChWithTimeout(ctx, ch, *initial, d.watcherSendTimeout) {
				slog.DebugContext(ctx, "timed out sending initial watch values")
				return
			}
		}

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

				sent := sendChWithTimeout(ctx, ch, WatchResult[types.WatchedKV]{
					Values:      change.Values,
					LowVersion:  change.LowVersion,
					HighVersion: change.HighVersion,
					Err:         change.Err,
				}, d.watcherSendTimeout)
				if !sent {
					slog.DebugContext(ctx, "timed out sending watch result")
					return
				}
			}
		}
	})
	return ch, nil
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
