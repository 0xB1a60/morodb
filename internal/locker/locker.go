// Package locker coordinates the instances sharing one bucket through a single locker.json object. It holds at most
// one maintenance lock (compaction or garbage collection) and, per instance id, the lowest version its watcher still
// needs and how far back its snapshot freezes hold the compaction. Every write is a put conditional on the ETag of
// the object, retried when another instance wins the race.
//
// Each entry carries a generation that its instance renews on every heartbeat. Sanitize relies on that: an entry
// whose generation is the same at its mark and at its sweep belongs to an instance that is gone.
package locker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/avast/retry-go/v5"
	"github.com/bytedance/sonic"
	"github.com/bytedance/sonic/decoder"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/0xB1a60/morodb/internal/objectstorage"
)

const (
	objectName = "locker.json"
)

type Client struct {
	objectStorageClient objectstorage.Client

	tracer  trace.Tracer
	metrics *metrics

	setRetryOpts []retry.Option

	id string

	stopMaintenanceFunc   atomic.Pointer[func()]
	currentWatcherVersion atomic.Uint64
	currentSnapshotFreeze atomic.Pointer[frozenPoint]

	needsCleanup atomic.Bool

	watcherWritten        bool
	snapshotFreezeWritten bool

	invokeCh chan struct{}

	stopCh chan struct{}
	done   chan struct{}
}

func New(metricProvider metric.MeterProvider, objectStorageClient objectstorage.Client, setRetryOpts []retry.Option) *Client {
	id := uuid.NewString()
	slog.Debug("locker",
		"id", id)

	m, err := newMetrics(id, metricProvider)
	if err != nil {
		log.Panicf("BUG: creating metrics: %v", err)
	}

	c := &Client{
		objectStorageClient: objectStorageClient,
		tracer:              otel.Tracer("locker"),
		metrics:             m,
		setRetryOpts:        setRetryOpts,
		id:                  id,
		invokeCh:            make(chan struct{}, 1),
		stopCh:              make(chan struct{}),
		done:                make(chan struct{}),
	}

	c.schedule()
	return c
}

type MaintenanceType string

const (
	CompactionMaintenance        MaintenanceType = "compaction"
	GarbageCollectionMaintenance MaintenanceType = "garbage_collection"
)

type Maintenance struct {
	OwnedBy string `json:"owned_by"`

	Generation string `json:"generation"`

	Type MaintenanceType `json:"type"`
}

type Watcher struct {
	Generation string `json:"generation"`

	Version uint64 `json:"version"`
}

type SnapshotFreeze struct {
	Generation string `json:"generation"`

	Version    uint64    `json:"version"`
	ServerTime time.Time `json:"server_time"`
}

type Locker struct {
	Maintenance *Maintenance `json:"compaction,omitempty"`

	Watchers map[string]Watcher `json:"watchers,omitempty"`

	SnapshotFreezes map[string]SnapshotFreeze `json:"snapshot_freezes,omitempty"`
}

func (c *Client) fetchLocker(ctx context.Context) (*Locker, *string, error) {
	lockerObject, err := c.objectStorageClient.GetObject(ctx, objectName)
	if err != nil {
		if errors.Is(err, objectstorage.ErrNoSuchKey) {
			return &Locker{}, nil, nil
		}
		return nil, nil, fmt.Errorf("retrieving locker object: %w", err)
	}

	var locker Locker
	if err := decoder.NewStreamDecoder(lockerObject.Body).Decode(&locker); err != nil {
		return nil, nil, fmt.Errorf("decoding locker: %w", err)
	}

	if err = lockerObject.Body.Close(); err != nil {
		return nil, nil, fmt.Errorf("closing object: %w", err)
	}
	return &locker, &lockerObject.Info.ETag, nil
}

func (c *Client) setLocker(ctx context.Context, setFunc func(current Locker) (*Locker, error)) (*Locker, error) {
	return retry.NewWithData[*Locker](c.setRetryOpts...).Do(func() (*Locker, error) {
		locker, etag, err := c.fetchLocker(ctx)
		if err != nil {
			return nil, retry.Unrecoverable(fmt.Errorf("fetching locker: %w", err))
		}

		newLocker, err := setFunc(*locker)
		if err != nil {
			return nil, retry.Unrecoverable(fmt.Errorf("setting locker state: %w", err))
		}

		if err := c.putLocker(ctx, newLocker, etag); err != nil {
			// losing the ETag race is the one failure worth retrying, against a freshly fetched locker
			if errors.Is(err, objectstorage.ErrPreconditionFailed) {
				return nil, err
			}
			return nil, retry.Unrecoverable(err)
		}
		return newLocker, nil
	})
}

func (c *Client) putLocker(ctx context.Context, l *Locker, etag *string) error {
	raw, err := sonic.Marshal(l)
	if err != nil {
		return fmt.Errorf("marshaling locker: %w", err)
	}

	putOpts := objectstorage.PutObjectOptions{
		ContentType: "application/json",
	}
	if etag != nil {
		putOpts.IfMatch = etag
	} else {
		putOpts.IfNoneMatch = new("*")
	}

	if err := c.objectStorageClient.PutObject(ctx, objectName, bytes.NewReader(raw), uint64(len(raw)), putOpts); err != nil {
		return fmt.Errorf("putting locker: %w", err)
	}
	return nil
}

func (c *Client) Close(ctx context.Context) error {
	close(c.stopCh)

	<-c.done

	if c.needsCleanup.Load() {
		set := func(current Locker) (*Locker, error) {
			delete(current.SnapshotFreezes, c.id)
			delete(current.Watchers, c.id)

			if current.Maintenance != nil && current.Maintenance.OwnedBy == c.id {
				current.Maintenance = nil
			}

			return &current, nil
		}

		if _, err := c.setLocker(ctx, set); err != nil {
			return fmt.Errorf("removing snapshot freeze/watcher: %w", err)
		}
	}
	return nil
}
