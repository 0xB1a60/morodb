package morodb

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type GetOption func(*GetConfig)

func WithGetReVerifyLatest() GetOption {
	return func(o *GetConfig) {
		o.ReVerifyLatest = true
	}
}

type GetConfig struct {
	// ReVerifyLatest re-syncs after fetching to guarantee the returned
	// data reflects the latest state. Without it, data is fetched after
	// a single sync and may be slightly stale.
	// WARNING: if new writes keep arriving while the re-sync runs, the
	// verification may never settle on a stable result. During periods of
	// high write volume this can cause an endless loop (or very long
	// delays).
	ReVerifyLatest bool
}

func (d *DatabaseImpl) GetKVs(ctx context.Context, keys []types.KVGet, opts ...GetOption) ([]types.KV, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}
	cfg := primitive.OptsToCfg[GetConfig](opts...)

	if err := types.ValidateKeys(keys); err != nil {
		return nil, userErr(err)
	}

	ctx, span := d.tracer.Start(ctx, "GetKVs")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	sm, err := d.changelogClient.Sync()
	if err != nil {
		return nil, primitive.ReportSpan(span, err)
	}

	kvs, err := d.getAt(ctx, keys, sm)
	if err != nil {
		return nil, primitive.ReportSpan(span, err)
	}

	if d.changelogClient.GetLatestKnownVersion() != sm.Version {
		return d.GetKVs(ctx, keys, opts...)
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
			return d.GetKVs(ctx, keys, opts...)
		}
	}

	slices.SortFunc(kvs, func(a, b types.KV) int {
		return cmp.Or(strings.Compare(a.Keyspace, b.Keyspace), strings.Compare(a.Key, b.Key))
	})
	return kvs, nil
}

func (d *DatabaseImpl) getAt(ctx context.Context, keys []types.KVGet, sm changelog.StorageMetadata) ([]types.KV, error) {
	if err := types.ValidateKeys(keys); err != nil {
		return nil, err
	}

	removeVersionFunc := d.vtrackerClient.Add(sm.Version)
	defer removeVersionFunc()

	logChanges, err := d.changelogClient.Get(ctx, sm.LowVersion, sm.Version, keys)
	if err != nil {
		return nil, err
	}

	serverTime := d.objectStorageClient.ServerTime()

	// when the log empty switch directly to the blocks
	if len(logChanges) == 0 {
		blockKVs, err := d.blockClient.Get(ctx, sm, serverTime, keys)
		if err != nil {
			return nil, fmt.Errorf("reading from blocks: %w", err)
		}

		return blockKVs, nil
	}

	logFound := make(map[types.KVGet]storage.Change, len(logChanges))
	for _, change := range logChanges {
		logFound[types.KVGet{
			Keyspace: change.Keyspace,
			Key:      change.Key,
		}] = change
	}

	blockSearch := make([]types.KVGet, 0, len(keys)-len(logFound))
	var kvs []types.KV
	for _, searchKey := range keys {
		change, ok := logFound[searchKey]
		if !ok {
			blockSearch = append(blockSearch, searchKey)
			continue
		}

		if change.IsDeleted {
			continue
		}

		newValue, err := d.changelogClient.ApplyWriteTimestamps(ctx, change)
		if err != nil {
			return nil, fmt.Errorf("applying server timestamps: %w", err)
		}

		var expiresAt *time.Time
		if change.ExpiresAt != nil {
			resolved, isExpired, err := expiremarker.IsExpired(*change.ExpiresAt, func() (*time.Time, error) {
				return d.changelogClient.GetWriteTimestampByVersion(ctx, change.Version)
			}, serverTime)
			if err != nil {
				return nil, fmt.Errorf("resolving expires at for keyspace/key: %s/%s: %w", change.Keyspace, change.Key, err)
			}

			if isExpired {
				continue
			}
			expiresAt = resolved
		}

		kvs = append(kvs, types.KV{
			Keyspace:  searchKey.Keyspace,
			Key:       searchKey.Key,
			Value:     newValue,
			Version:   change.Version,
			ExpiresAt: expiresAt,
		})
	}

	if len(blockSearch) != 0 {
		blockKVs, err := d.blockClient.Get(ctx, sm, serverTime, blockSearch)
		if err != nil {
			return nil, fmt.Errorf("reading from blocks: %w", err)
		}

		kvs = append(kvs, blockKVs...)
	}
	return kvs, nil
}
