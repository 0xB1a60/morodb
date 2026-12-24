package morodb

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"slices"
	"sync"

	"github.com/samber/lo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/ioconcurrency"
	"github.com/0xB1a60/morodb/internal/logpresence"
	"github.com/0xB1a60/morodb/internal/presenceiter"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/internal/slicegroup"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type ListKeyspacesOption func(*ListKeyspacesConfig)

func WithListKeyspacesReVerifyLatest() ListKeyspacesOption {
	return func(o *ListKeyspacesConfig) {
		o.ReVerifyLatest = true
	}
}

type ListKeyspacesConfig struct {
	// ReVerifyLatest re-syncs after fetching to guarantee the returned
	// data reflects the latest state. Without it, data is fetched after
	// a single sync and may be slightly stale.
	// WARNING: if new writes keep arriving while the re-sync runs, the
	// verification may never settle on a stable result. During periods of
	// high write volume this can cause an endless loop (or very long
	// delays).
	ReVerifyLatest bool
}

type Keyspace struct {
	Name string
}

func (d *DatabaseImpl) ListKeyspaces(ctx context.Context, opts ...ListKeyspacesOption) ([]Keyspace, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}
	cfg := primitive.OptsToCfg[ListKeyspacesConfig](opts...)

	ctx, span := d.tracer.Start(ctx, "ListKeyspaces")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	sm, err := d.changelogClient.Sync()
	if err != nil {
		return nil, primitive.ReportSpan(span, err)
	}

	isReVerify := func() (bool, error) {
		if d.changelogClient.GetLatestKnownVersion() != sm.Version {
			return true, nil
		}

		if cfg.ReVerifyLatest {
			previousVersion := sm.Version

			sm, err = d.changelogClient.Sync()
			if err != nil {
				return false, err
			}

			if previousVersion != sm.Version {
				slog.DebugContext(ctx, "while querying version hard changed, retrying",
					"latest", sm.Version,
					"started", previousVersion)
				return true, nil
			}
		}
		return false, nil
	}

	// fast path
	// no blocks, check only the log
	if len(sm.Blocks) == 0 {
		keyspaces, listErr := d.listActiveKeyspaces(ctx, sm)
		if listErr != nil {
			return nil, primitive.ReportSpan(span, listErr)
		}

		reVerify, reVerifyErr := isReVerify()
		if reVerifyErr != nil {
			return nil, primitive.ReportSpan(span,
				fmt.Errorf("resolving re-verify: %w", reVerifyErr))
		}

		if reVerify {
			return d.ListKeyspaces(ctx, opts...)
		}

		return sortKeyspaces(lo.Map(keyspaces, func(item string, _ int) Keyspace {
			return Keyspace{
				Name: item,
			}
		})), nil
	}

	// fast path
	// there are blocks, but the log does not contain deleted or expiring
	keyspaces, err := d.changelogClient.ListKeyspaces(ctx, sm.LowVersion, sm.Version)
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("listing keyspaces: %w", err))
	}

	// keys in the blocks that do not expire, only they are surely live without reading the blocks
	blockCounts := map[string]uint64{}
	nonExpiringBlockCounts := map[string]uint64{}
	for _, block := range sm.Blocks {
		blockCounts[block.Keyspace] += block.Count
		nonExpiringBlockCounts[block.Keyspace] += block.Count - block.ExpiringCount
	}

	_, needsCheck := lo.Find(keyspaces, func(item types.KeyspaceStatus) bool {
		return item.HasDeleted || item.HasExpiring
	})

	// a keyspace only in the blocks, with every key expiring, could have all of them expired
	if !needsCheck {
		for keyspace, nonExpiringCount := range nonExpiringBlockCounts {
			if nonExpiringCount > 0 {
				continue
			}

			if !lo.ContainsBy(keyspaces, func(item types.KeyspaceStatus) bool {
				return item.Name == keyspace
			}) {
				needsCheck = true
				break
			}
		}
	}

	if !needsCheck {
		values := make(map[string]struct{}, len(keyspaces)+len(blockCounts))

		for _, ks := range keyspaces {
			values[ks.Name] = struct{}{}
		}

		for keyspace := range blockCounts {
			values[keyspace] = struct{}{}
		}

		reVerify, reVerifyErr := isReVerify()
		if reVerifyErr != nil {
			return nil, primitive.ReportSpan(span,
				fmt.Errorf("resolving re-verify: %w", reVerifyErr))
		}

		if reVerify {
			return d.ListKeyspaces(ctx, opts...)
		}

		return sortKeyspaces(lo.MapToSlice(values, func(item string, _ struct{}) Keyspace {
			return Keyspace{
				Name: item,
			}
		})), nil
	}

	// semi-fast path
	// compare non-expiring block count and delete count for changelog
	// if non-expiring block count > delete count include it otherwise bail
	foundKeyspaces := map[string]struct{}{}
	keyspacesToRecheck := map[string]struct{}{}
	for _, keyspace := range keyspaces {
		// expired keys are not part of the deleted count, so the counts cannot be compared
		if keyspace.HasExpiring {
			keyspacesToRecheck[keyspace.Name] = struct{}{}
			continue
		}

		if keyspace.HasDeleted {
			// expiring keys in the blocks could have expired, so only the non-expiring ones are compared
			if nonExpiringBlockCounts[keyspace.Name] > keyspace.DeletedCount {
				foundKeyspaces[keyspace.Name] = struct{}{}
			} else {
				keyspacesToRecheck[keyspace.Name] = struct{}{}
			}
			continue
		}
		foundKeyspaces[keyspace.Name] = struct{}{}
	}

	for keyspace := range blockCounts {
		if _, ok := keyspacesToRecheck[keyspace]; ok {
			continue
		}
		if _, ok := foundKeyspaces[keyspace]; ok {
			continue
		}

		// only in the blocks, with every key expiring, could have all of them expired
		if nonExpiringBlockCounts[keyspace] == 0 {
			keyspacesToRecheck[keyspace] = struct{}{}
			continue
		}
		foundKeyspaces[keyspace] = struct{}{}
	}

	if len(keyspacesToRecheck) == 0 {
		reVerify, reVerifyErr := isReVerify()
		if reVerifyErr != nil {
			return nil, primitive.ReportSpan(span,
				fmt.Errorf("resolving re-verify: %w", reVerifyErr))
		}

		if reVerify {
			return d.ListKeyspaces(ctx, opts...)
		}

		return sortKeyspaces(lo.MapToSlice(foundKeyspaces, func(key string, value struct{}) Keyspace {
			return Keyspace{
				Name: key,
			}
		})), nil
	}

	// slow path
	// a live key can be either in the log or in the blocks, the log is cheaper so check it first
	activeKeyspaces, err := d.listActiveKeyspaces(ctx, sm)
	if err != nil {
		return nil, primitive.ReportSpan(span, err)
	}

	for _, keyspace := range activeKeyspaces {
		foundKeyspaces[keyspace] = struct{}{}
		delete(keyspacesToRecheck, keyspace)
	}

	// no live keys in the log and no blocks, nothing left to check
	for keyspace := range keyspacesToRecheck {
		if _, ok := blockCounts[keyspace]; !ok {
			delete(keyspacesToRecheck, keyspace)
		}
	}

	currentServerTime := d.objectStorageClient.ServerTime()

	var mu sync.Mutex

	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(ioconcurrency.Max)

	for keyspace := range keyspacesToRecheck {
		g.Go(func() error {
			innerCtx, innerSpan := d.tracer.Start(gCtx, "CheckKeyspace",
				trace.WithAttributes(attribute.String("keyspace", keyspace)))
			defer innerSpan.End()

			blocks, releaseBlocks, recheckErr := d.blockClient.ReadBlocks(innerCtx, sm, keyspace)
			if recheckErr != nil {
				return fmt.Errorf("reading blocks: %w", recheckErr)
			}
			defer releaseBlocks()

			if len(blocks) == 0 {
				log.Panicf("BUG: blocks should not be empty, keyspace: %s", keyspace)
			}

			release := ioconcurrency.Limit()
			defer release()

			iter, recheckErr := presenceiter.New(innerCtx, currentServerTime, sm, keyspace, d.changelogClient, blocks)
			if recheckErr != nil {
				return fmt.Errorf("creating presence iter: %w", recheckErr)
			}

			isEmpty, recheckErr := iter.IsEmpty(innerCtx)
			if recheckErr != nil {
				return errors.Join(fmt.Errorf("iterating present keyspaces: %w", recheckErr), iter.Close())
			}

			if recheckErr = iter.Close(); recheckErr != nil {
				return fmt.Errorf("closing iterator: %w", recheckErr)
			}

			if !isEmpty {
				mu.Lock()
				foundKeyspaces[keyspace] = struct{}{}
				mu.Unlock()
			}
			return nil
		})
	}

	if err = g.Wait(); err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("waiting for keyspaces: %w", err))
	}

	reVerify, err := isReVerify()
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("resolving re-verify: %w", err))
	}

	if reVerify {
		return d.ListKeyspaces(ctx, opts...)
	}

	return sortKeyspaces(lo.MapToSlice(foundKeyspaces, func(key string, value struct{}) Keyspace {
		return Keyspace{
			Name: key,
		}
	})), nil
}

// listActiveKeyspaces returns the keyspaces that have at least one non-deleted and
// non-expired key in the log, in no particular order. Blocks are not checked.
func (d *DatabaseImpl) listActiveKeyspaces(ctx context.Context, sm changelog.StorageMetadata) ([]string, error) {
	activeKeyspaces, err := d.changelogClient.ListActiveKeyspaces(ctx, sm.LowVersion, sm.Version)
	if err != nil {
		return nil, fmt.Errorf("listing active keyspaces: %w", err)
	}

	logPresence := logpresence.New(d.objectStorageClient.ServerTime(), sm, d.changelogClient, d.vtrackerClient)

	sg := slicegroup.New[string](ctx)

	keyspaces := make([]string, 0, len(activeKeyspaces))
	for _, activeKeyspace := range activeKeyspaces {
		if !activeKeyspace.HasExpiring {
			keyspaces = append(keyspaces, activeKeyspace.Name)
			continue
		}

		sg.GoMany(func(ctx context.Context) ([]string, error) {
			hasLiveKey, checkErr := logPresence.HasLiveKey(ctx, activeKeyspace.Name)
			if checkErr != nil {
				return nil, fmt.Errorf("checking keyspace %q for a live key: %w", activeKeyspace.Name, checkErr)
			}

			if !hasLiveKey {
				return nil, nil
			}
			return []string{activeKeyspace.Name}, nil
		})
	}

	checkedKeyspaces, err := sg.Wait()
	if err != nil {
		return nil, err
	}
	return append(keyspaces, checkedKeyspaces...), nil
}

func sortKeyspaces(keyspaces []Keyspace) []Keyspace {
	slices.SortFunc(keyspaces, func(a, b Keyspace) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return keyspaces
}
