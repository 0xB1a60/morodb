package morodb

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/internal/changelog"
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

// WithWatchSnapshot starts the watch after the snapshot instead of at the current version
func WithWatchSnapshot(snapshot types.SnapshotRead) WatchOption {
	return func(o *WatchConfig) {
		o.Snapshot = &snapshot
	}
}

type WatchConfig struct {
	// IncludeInitial sends the current values of WatchFilter.Keys as the first result, before any change.
	// Missing and expired keys are left out, so the first result can be empty.
	// Only allowed with WatchFilter.Keys
	IncludeInitial bool

	// Snapshot sends what has changed after it as the first result, when there is anything. The keys that expired
	// since then are sent as deletes. It can be from a WatchResult or from NewSnapshot, and of any instance.
	// The watch does not freeze it: WatchKVs fails with ErrSnapshotTooOld when a compaction went past it, then
	// watch again with IncludeInitial, and treat the watched keys that are not in the first result as deleted.
	// Only allowed with WatchFilter.Keys, and not together with IncludeInitial
	Snapshot *types.SnapshotRead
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

	if cfg.Snapshot != nil {
		// held before syncing, so that the changes after it are not removed from the local replay log
		releaseSnapshot := d.vtrackerClient.Add(cfg.Snapshot.Version())
		defer releaseSnapshot()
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
	case cfg.Snapshot != nil:
		resumed, resumeErr := d.resumeWatch(ctx, wf, *cfg.Snapshot, sm, start.Time)
		if resumeErr != nil {
			return nil, resumeErr
		}
		start = *resumed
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
			Snapshot: new(types.NewSnapshotRead(start.Version, start.Time)),
		}

		for _, kv := range kvs {
			addExpiry(&start, kv.Keyspace, kv.Key, kv.Version, kv.ExpiresAt)
		}
	case len(wf.Keys) != 0:
		// the keys that already exist can expire without being changed
		kvs, existErr := d.existAt(ctx, wf.Keys, sm, start.Time)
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

// resumeWatch returns the start at the synced version and the current server time, with what was missed since the snapshot
func (d *DatabaseImpl) resumeWatch(ctx context.Context, wf types.WatchFilter, snapshot types.SnapshotRead,
	sm changelog.StorageMetadata, currentServerTime time.Time) (*changewatcher.Start, error) {
	if err := validateSnapshotRead(sm, snapshot, currentServerTime); err != nil {
		return nil, err
	}

	start := &changewatcher.Start{
		Version: snapshot.Version(),
		Time:    snapshot.ServerTime(),
	}

	snapshotSm := sm
	snapshotSm.Version = snapshot.Version()

	kvs, err := d.existAt(ctx, wf.Keys, snapshotSm, snapshot.ServerTime())
	if err != nil {
		return nil, fmt.Errorf("reading expire times: %w", err)
	}
	for _, kv := range kvs {
		addExpiry(start, kv.Keyspace, kv.Key, kv.Version, kv.ExpiresAt)
	}

	if err = d.changeWatcherClient.Resume(ctx, wf, start, sm.Version, currentServerTime); err != nil {
		return nil, fmt.Errorf("reading missed changes: %w", err)
	}
	return start, nil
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
	if c.Snapshot != nil {
		if err := c.Snapshot.Validate(); err != nil {
			return err
		}

		if len(wf.Keys) == 0 {
			return fmt.Errorf("a watch from a snapshot requires keys")
		}

		if c.IncludeInitial {
			return fmt.Errorf("initial values cannot be combined with a snapshot")
		}
	}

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
