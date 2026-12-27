package maintenance

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/primitive"
)

type GarbageCollectionResult struct {
	Skipped bool

	LogCount   uint64
	BlockCount uint64
}

// GarbageCollect deletes the objects nothing references anymore: the logs covered by a compaction and the blocks
// left out of the current block set. It runs in two phases, as an instance may still be downloading a log that was
// just compacted, and deleting it right away would fail that download:
//   - mark: gather the unreferenced objects
//   - sweep: after a wait, delete the gathered objects that are still unreferenced
//
// skipWait is only for tests, it skips the wait between the phases.
func (c *Client) GarbageCollect(ctx context.Context, skipWait bool) (*GarbageCollectionResult, error) {
	ctx, span := c.tracer.Start(ctx, "GarbageCollect")
	defer span.End()

	ctx, _, finishMaintenance, err := c.lockerClient.StartMaintenance(ctx, locker.GarbageCollectionMaintenance)
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("acquiring maintenance lock: %w", err))
	}
	defer finishMaintenance()

	resetMaintenanceActive := c.metrics.setMaintenanceActive(locker.GarbageCollectionMaintenance)
	defer resetMaintenanceActive()

	clean, err := c.gatherUnlinkedRemoteObjects(ctx)
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("gathering unlinked remote objects: %w", err))
	}

	if len(clean.blockObjects) == 0 && len(clean.logObjects) == 0 {
		return &GarbageCollectionResult{
			Skipped: true,
		}, nil
	}

	if !skipWait {
		// long enough for the downloads started before the mark to finish
		const sweepDelay = 10 * time.Minute
		select {
		case <-time.After(sweepDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	res, err := c.cleanUnlinkedRemoteObjects(ctx, *clean)
	if err != nil {
		return nil, primitive.ReportSpan(span,
			fmt.Errorf("cleaning unlinked remote objects: %w", err))
	}
	return res, nil
}

type unlinkedRemoteObjects struct {
	logObjects   []string
	blockObjects map[string]struct{}
}

func (c *Client) gatherUnlinkedRemoteObjects(ctx context.Context) (*unlinkedRemoteObjects, error) {
	blockObjects := c.objectStorageClient.ListObjects(ctx, objectstorage.ListObjectsOptions{
		Prefix: new(block.Dir + "/"),
	})

	blockObjectsFound := make(map[string]struct{})
	for object, err := range blockObjects {
		if err != nil {
			return nil, fmt.Errorf("listing block objects: %w", err)
		}

		blockObjectsFound[object.Key] = struct{}{}
	}

	sm, err := c.changelogClient.Sync()
	if err != nil {
		return nil, fmt.Errorf("syncing changelog: %w", err)
	}

	removableLogs, err := c.gatherRemovableChangelogs(ctx)
	if err != nil {
		return nil, fmt.Errorf("gathering removable changelogs: %w", err)
	}

	removeReferencedBlocks(blockObjectsFound, sm.Blocks)

	return &unlinkedRemoteObjects{
		logObjects:   removableLogs,
		blockObjects: blockObjectsFound,
	}, nil
}

func (c *Client) gatherRemovableChangelogs(ctx context.Context) ([]string, error) {
	changelogFiles, err := c.changelogClient.FetchChangelogs(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("fetching changelogs: %w", err)
	}

	removableChangelogs := selectRemovableChangelogs(changelogFiles)

	return lo.Map(removableChangelogs, func(item changelog.ChangelogObject, index int) string {
		return changelog.LogPath(item.Version)
	}), nil
}

// selectRemovableChangelogs returns the changelogs a compaction already covers: every changelog at or below the
// highest LowVersion of the compaction changelogs, older compaction changelogs included.
// changelogFiles must be sorted by version.
func selectRemovableChangelogs(changelogFiles []changelog.ChangelogObject) []changelog.ChangelogObject {
	var (
		maxLow uint64
		found  bool
	)

	for _, o := range changelogFiles {
		m := o.Metadata
		if m.CompactionType == nil {
			continue
		}
		if !found || *m.LowVersion > maxLow {
			maxLow = *m.LowVersion
			found = true
		}
	}

	if !found {
		return nil
	}

	// Input is version-sorted, so everything <= maxLow is a prefix.
	end := sort.Search(len(changelogFiles), func(i int) bool {
		return changelogFiles[i].Version > maxLow
	})

	if end == 0 {
		return nil
	}
	return changelogFiles[:end]
}

// removeReferencedBlocks deletes from blockObjects the block and index objects of blocks
func removeReferencedBlocks(blockObjects map[string]struct{}, blocks []storage.BlockFile) {
	for _, blockFile := range blocks {
		basePath := block.BasePath(blockFile.KeyspacePath, blockFile.Name)
		delete(blockObjects, basePath+block.FileExtension)
		delete(blockObjects, basePath+block.IndexFileExtension)
	}
}

func (c *Client) cleanUnlinkedRemoteObjects(ctx context.Context, objects unlinkedRemoteObjects) (*GarbageCollectionResult, error) {
	// synced again before deleting: a block referenced by metadata written during the wait must be kept
	sm, err := c.changelogClient.Sync()
	if err != nil {
		return nil, fmt.Errorf("syncing changelog: %w", err)
	}

	removeReferencedBlocks(objects.blockObjects, sm.Blocks)

	objectsToClean := slices.Concat(objects.logObjects, lo.Keys(objects.blockObjects))

	if len(objectsToClean) == 0 {
		return &GarbageCollectionResult{}, nil
	}

	if err = c.objectStorageClient.RemoveObjects(ctx, objectsToClean); err != nil {
		return nil, fmt.Errorf("removing objects: %w", err)
	}
	return &GarbageCollectionResult{
		LogCount:   uint64(len(objects.logObjects)),
		BlockCount: uint64(len(objects.blockObjects)),
	}, nil
}
