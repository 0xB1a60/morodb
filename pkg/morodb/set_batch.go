package morodb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/avast/retry-go/v5"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/pkg/batcher"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type setBatchState struct {
	Size int
}

func buildSetBatcher(changelogClient *changelog.Client, setBatchCfg *SetBatchConfig, setRetryOpts []retry.Option) *batcher.Batcher[types.KVSet, *SetResult, setBatchState] {
	return batcher.New(batcher.Config[types.KVSet, *SetResult, setBatchState]{
		MaxWait: setBatchCfg.Interval,
		Flush: func(ctx context.Context, items []types.KVSet, _ setBatchState) (*SetResult, error) {
			return miniSet(ctx, changelogClient, items, setRetryOpts)
		},
		ShouldSplit: func(state *setBatchState, values []types.KVSet) bool {
			for _, value := range values {
				state.Size += len(value.Keyspace)
				state.Size += len(value.Key)
				state.Size += len(value.Value)
			}
			return state.Size >= setBatchCfg.MaxSize
		},
	})
}

func miniSet(ctx context.Context, changelogClient *changelog.Client,
	items []types.KVSet, setRetryOpts []retry.Option) (*SetResult, error) {
	items = dropOverwrittenItems(ctx, items)

	isFirst := true
	version, err := retry.NewWithData[uint64](setRetryOpts...).Do(func() (uint64, error) {
		var compression bool

		// Try an optimistic write first, skipping the sync step. This saves a stat
		// and possibly a list operation. On conflict, fall back to the normal sync path.
		if !isFirst || !changelogClient.CanSkipSync() {
			sm, err := changelogClient.Sync()
			if err != nil {
				return 0, fmt.Errorf("syncing changelog: %w", err)
			}
			compression = sm.Settings.Compression
		} else {
			compression = changelogClient.CurrentSettings().Compression
		}
		isFirst = false

		version, err := changelogClient.Set(ctx, compression, nil,
			items, nil, nil, false)
		if err != nil {
			if errors.Is(err, changelog.ErrConflict) {
				return 0, err
			}
			return 0, retry.Unrecoverable(err)
		}
		return version, nil
	})
	if err != nil {
		return nil, fmt.Errorf("setting values: %w", err)
	}
	return &SetResult{Version: version}, nil
}

// dropOverwrittenItems keeps only the last item for each keyspace and key, as
// separate submissions in the same batch can set the same key. The order of the
// remaining items is preserved. It modifies items in place.
func dropOverwrittenItems(ctx context.Context, items []types.KVSet) []types.KVSet {
	lastIndexes := make(map[types.KVGet]int, len(items))
	for i, item := range items {
		lastIndexes[types.KVGet{Keyspace: item.Keyspace, Key: item.Key}] = i
	}

	if len(lastIndexes) == len(items) {
		return items
	}

	kept := items[:0]
	for i, item := range items {
		if lastIndexes[types.KVGet{Keyspace: item.Keyspace, Key: item.Key}] != i {
			slog.InfoContext(ctx, "dropping batched item, overwritten by a later item in the same batch",
				"keyspace", item.Keyspace,
				"key", item.Key)
			continue
		}
		kept = append(kept, item)
	}
	return kept
}
