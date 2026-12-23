package changelog

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"time"

	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/slicegroup"
)

type ChangelogObject struct {
	Version      uint64
	Size         int64
	Etag         string
	LastModified time.Time

	Metadata MetadataChange
}

func (c *Client) FetchChangelogs(ctx context.Context, lowVersion *uint64) ([]ChangelogObject, error) {
	listOpts := objectstorage.ListObjectsOptions{
		Prefix: new(Dir + "/"),
	}
	if lowVersion != nil {
		listOpts.StartAfter = new(LogPath(*lowVersion))
	}

	var changelogs []ChangelogObject
	if c.cfg.MinioFamilyGapListMitigation {
		for {
			versions := make([]uint64, 0)

			objects := c.objectStorageClient.ListObjects(ctx, listOpts)
			for object, err := range objects {
				if err != nil {
					return nil, fmt.Errorf("listing objects: %w", err)
				}

				versions = append(versions, versionFromKey(object.Key))
			}

			if len(versions) == 0 {
				break
			}

			if !IsSequential(versions) {
				c.metrics.markListGapOccurrence(ctx)
				continue
			}

			g := slicegroup.New[ChangelogObject](ctx, slicegroup.WithLimit(runtime.NumCPU()))

			for _, version := range versions {
				g.Go(func(ctx context.Context) (*ChangelogObject, error) {
					key := LogPath(version)

					obj, err := c.objectStorageClient.StatObject(ctx, key)
					if err != nil {
						return nil, fmt.Errorf("getting object(%s): %w", key, err)
					}

					return &ChangelogObject{
						Version:      versionFromKey(obj.Key),
						Size:         obj.Size,
						Etag:         obj.ETag,
						LastModified: obj.LastModified,
						Metadata:     ParseObjectMetadata(obj.Metadata),
					}, nil
				})
			}

			files, err := g.Wait()
			if err != nil {
				return nil, err
			}

			if lowVersion != nil {
				ok, err := c.isFirstInProperOrder(ctx, files, *lowVersion)
				if err != nil {
					return nil, err
				}
				if !ok {
					c.metrics.markListGapOccurrence(ctx)
					continue
				}
			}

			changelogs = files
			break
		}
	} else {
		g := slicegroup.New[ChangelogObject](ctx, slicegroup.WithLimit(runtime.NumCPU()))

		objects := c.objectStorageClient.ListObjects(ctx, listOpts)
		for object, err := range objects {
			if err != nil {
				return nil, fmt.Errorf("listing objects: %w", err)
			}

			g.Go(func(ctx context.Context) (*ChangelogObject, error) {
				obj, err := c.objectStorageClient.StatObject(ctx, object.Key)
				if err != nil {
					return nil, fmt.Errorf("getting object(%s): %w", object.Key, err)
				}

				return &ChangelogObject{
					Version:      versionFromKey(object.Key),
					Size:         obj.Size,
					Etag:         object.ETag,
					LastModified: object.LastModified,
					Metadata:     ParseObjectMetadata(obj.Metadata),
				}, nil
			})
		}

		files, err := g.Wait()
		if err != nil {
			return nil, err
		}
		changelogs = files
	}

	slices.SortFunc(changelogs, func(a, b ChangelogObject) int {
		return cmp.Compare(a.Version, b.Version)
	})

	return changelogs, nil
}

func (c *Client) isFirstInProperOrder(ctx context.Context, changelogs []ChangelogObject, lowVersion uint64) (bool, error) {
	first := changelogs[0]
	if lowVersion != 0 {
		return first.Version == lowVersion+1 ||
			(first.Metadata.LowVersion != nil && *first.Metadata.LowVersion == lowVersion), nil
	}

	// without a low version, the first listed log is in order only when no log comes before it
	_, err := c.objectStorageClient.StatObject(ctx, LogPath(first.Version-1))
	if err == nil {
		return false, nil
	}
	if errors.Is(err, objectstorage.ErrNoSuchKey) {
		return true, nil
	}
	return false, fmt.Errorf("getting stat of object: %w", err)
}
