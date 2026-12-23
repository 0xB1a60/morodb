package changelog

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/tidwall/sjson"

	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/stopchctx"
)

func persistPendingWriteTimestamps(store *storage.Storage, pendingWriteTimestamps *primitive.SyncMap[uint64, time.Time]) {
	values := pendingWriteTimestamps.CollectAndDrop()

	if err := store.PersistWriteTimestamps(context.Background(), values); err != nil {
		slog.Error("err persisting write timestamps",
			"err", err)
	}
}

func (c *Client) GetWriteTimestampByVersion(ctx context.Context, version uint64) (*time.Time, error) {
	// fast path
	t, ok := c.writeTimestamps.Get(version)
	if ok {
		return &t, nil
	}

	// avg path
	storageTime, err := c.storage.LoadWriteTimestamp(ctx, version)
	if err != nil {
		slog.ErrorContext(ctx, "err loading write timestamps",
			"version", version,
			"err", err)
	}
	if storageTime != nil {
		c.writeTimestamps.Add(version, *storageTime)
		return storageTime, nil
	}

	// slow path
	objectInfo, err, _ := c.writeTimestampSF.Do(version, func() (*objectstorage.DetailedObjectInfo, error) {
		statCtx, cancelStat := stopchctx.For(c.stopCh)
		defer cancelStat()

		return c.objectStorageClient.StatObject(statCtx, LogPath(version))
	})
	if err != nil {
		if errors.Is(err, objectstorage.ErrNoSuchKey) {
			log.Panicf("BUG: reading write timestamp from a log that does not exist: %v", err)
		}
		return nil, fmt.Errorf("getting stat of log object (%d) for server timestamp: %w", version, err)
	}

	c.rememberWriteTimestamp(version, objectInfo.LastModified)

	return &objectInfo.LastModified, nil
}

// rememberWriteTimestamp caches the write timestamp and persists it to the storage in the background
func (c *Client) rememberWriteTimestamp(version uint64, t time.Time) {
	c.writeTimestamps.Add(version, t)
	c.pendingWriteTimestamps.Store(version, t)
	c.pendingWriteTimestampsPersister.Do()
}

func (c *Client) ApplyWriteTimestamps(ctx context.Context, change storage.Change) ([]byte, error) {
	if len(change.Metadata) == 0 {
		return change.Value, nil
	}

	var metadata storage.KVMetadata
	if err := cbor.Unmarshal(change.Metadata, &metadata); err != nil {
		return nil, fmt.Errorf("unmarshaling metadata: %w", err)
	}

	if len(metadata.WriteTimestampPaths) == 0 {
		return change.Value, nil
	}

	t, err := c.GetWriteTimestampByVersion(ctx, change.Version)
	if err != nil {
		return nil, fmt.Errorf("fetching server timestamps for version (%d): %w", change.Version, err)
	}

	formatted := t.Format(time.RFC3339)

	newValue := change.Value
	for _, wp := range metadata.WriteTimestampPaths {
		set, err := sjson.SetBytes(newValue, wp, formatted)
		if err != nil {
			return nil, fmt.Errorf("setting server timestamp for path(%s): %w", wp, err)
		}
		newValue = set
	}
	return newValue, nil
}
