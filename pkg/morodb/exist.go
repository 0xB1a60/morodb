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

type ExistOption func(*ExistConfig)

func WithExistReVerifyLatest() ExistOption {
	return func(o *ExistConfig) {
		o.ReVerifyLatest = true
	}
}

type ExistConfig struct {
	// ReVerifyLatest re-syncs after fetching to guarantee the returned
	// data reflects the latest state. Without it, data is fetched after
	// a single sync and may be slightly stale.
	// WARNING: if new writes keep arriving while the re-sync runs, the
	// verification may never settle on a stable result. During periods of
	// high write volume this can cause an endless loop (or very long
	// delays).
	ReVerifyLatest bool
}

func (d *DatabaseImpl) ExistKVs(ctx context.Context, keys []types.KVGet, opts ...ExistOption) ([]types.KeyVersioned, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}
	cfg := primitive.OptsToCfg[ExistConfig](opts...)

	if err := types.ValidateKeys(keys); err != nil {
		return nil, userErr(err)
	}

	ctx, span := d.tracer.Start(ctx, "ExistKVs")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	sm, err := d.changelogClient.Sync()
	if err != nil {
		return nil, primitive.ReportSpan(span, err)
	}

	foundKeys, err := d.existAt(ctx, keys, sm, d.objectStorageClient.ServerTime())
	if err != nil {
		return nil, primitive.ReportSpan(span, err)
	}

	if d.changelogClient.GetLatestKnownVersion() != sm.Version {
		return d.ExistKVs(ctx, keys, opts...)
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
			return d.ExistKVs(ctx, keys, opts...)
		}
	}

	slices.SortFunc(foundKeys, func(a, b types.KeyVersioned) int {
		return cmp.Or(strings.Compare(a.Keyspace, b.Keyspace), strings.Compare(a.Key, b.Key))
	})
	return foundKeys, nil
}

// existAt returns the keys that exist at the version of sm, and have not expired at serverTime
func (d *DatabaseImpl) existAt(ctx context.Context, keys []types.KVGet, sm changelog.StorageMetadata, serverTime time.Time) ([]types.KeyVersioned, error) {
	removeVersionFunc := d.vtrackerClient.Add(sm.Version)
	defer removeVersionFunc()

	logKeys, err := d.changelogClient.GetKeys(ctx, sm.LowVersion, sm.Version, keys)
	if err != nil {
		return nil, err
	}

	// when the log empty switch directly to the blocks
	if len(logKeys) == 0 {
		blockKVs, err := d.blockClient.Exist(ctx, sm, serverTime, keys)
		if err != nil {
			return nil, fmt.Errorf("reading from blocks: %w", err)
		}
		return blockKVs, nil
	}

	logFound := make(map[types.KVGet]storage.KeyChange, len(logKeys))
	for _, change := range logKeys {
		logFound[types.KVGet{
			Keyspace: change.Keyspace,
			Key:      change.Key,
		}] = change
	}

	blockSearch := make([]types.KVGet, 0, len(keys)-len(logFound))
	foundKeys := make([]types.KeyVersioned, 0, len(keys))
	for _, searchKey := range keys {
		change, ok := logFound[searchKey]
		if !ok {
			blockSearch = append(blockSearch, searchKey)
			continue
		}

		if change.IsDeleted {
			continue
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

		foundKeys = append(foundKeys, types.KeyVersioned{
			Keyspace:  change.Keyspace,
			Key:       change.Key,
			Version:   change.Version,
			ExpiresAt: expiresAt,
		})
	}

	if len(blockSearch) != 0 {
		kvs, err := d.blockClient.Exist(ctx, sm, serverTime, blockSearch)
		if err != nil {
			return nil, fmt.Errorf("reading from blocks: %w", err)
		}
		foundKeys = append(foundKeys, kvs...)
	}
	return foundKeys, nil
}
