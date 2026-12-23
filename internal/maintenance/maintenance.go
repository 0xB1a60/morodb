package maintenance

import (
	"log"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/vfs"
)

type Client struct {
	objectStorageClient objectstorage.Client

	vfsClient       vfs.Client
	changelogClient *changelog.Client

	blockClient *block.Client

	lockerClient *locker.Client

	tracer  trace.Tracer
	metrics *metrics
}

func New(metricProvider metric.MeterProvider, vfsClient vfs.Client, blockClient *block.Client, objectStorageClient objectstorage.Client,
	changelogClient *changelog.Client, lockerClient *locker.Client) *Client {
	m, err := newMetrics(metricProvider)
	if err != nil {
		log.Panicf("BUG: creating metrics: %v", err)
	}

	return &Client{
		objectStorageClient: objectStorageClient,
		vfsClient:           vfsClient,
		changelogClient:     changelogClient,
		blockClient:         blockClient,
		lockerClient:        lockerClient,
		tracer:              otel.Tracer("maintenance"),
		metrics:             m,
	}
}
