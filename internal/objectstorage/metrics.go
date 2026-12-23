package objectstorage

import (
	"context"
	"io"
	"iter"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

var (
	opCreateBucket  = metric.WithAttributes(attribute.String("op", "create_bucket"))
	opListObjects   = metric.WithAttributes(attribute.String("op", "list_objects"))
	opStatObject    = metric.WithAttributes(attribute.String("op", "stat_object"))
	opGetObject     = metric.WithAttributes(attribute.String("op", "get_object"))
	opPutObject     = metric.WithAttributes(attribute.String("op", "put_object"))
	opRemoveObjects = metric.WithAttributes(attribute.String("op", "remove_objects"))
)

type metricsClientWrapper struct {
	client Client

	opsTotalCounter metric.Int64Counter
}

func (m *metricsClientWrapper) Server() ServerInfo {
	return m.client.Server()
}

func (m *metricsClientWrapper) ServerTime() time.Time {
	return m.client.ServerTime()
}

func (m *metricsClientWrapper) CreateBucket(ctx context.Context) error {
	m.opsTotalCounter.Add(ctx, 1, opCreateBucket)
	return m.client.CreateBucket(ctx)
}

func (m *metricsClientWrapper) ListObjects(ctx context.Context, opts ListObjectsOptions) iter.Seq2[*ObjectInfo, error] {
	m.opsTotalCounter.Add(ctx, 1, opListObjects)
	return m.client.ListObjects(ctx, opts)
}

func (m *metricsClientWrapper) StatObject(ctx context.Context, objectName string) (*DetailedObjectInfo, error) {
	m.opsTotalCounter.Add(ctx, 1, opStatObject)
	return m.client.StatObject(ctx, objectName)
}

func (m *metricsClientWrapper) GetObject(ctx context.Context, objectName string) (*ObjectWithBody, error) {
	m.opsTotalCounter.Add(ctx, 1, opGetObject)
	return m.client.GetObject(ctx, objectName)
}

func (m *metricsClientWrapper) PutObject(ctx context.Context, objectName string, reader io.ReadSeeker, size uint64, opts PutObjectOptions) error {
	m.opsTotalCounter.Add(ctx, 1, opPutObject)
	return m.client.PutObject(ctx, objectName, reader, size, opts)
}

func (m *metricsClientWrapper) RemoveObjects(ctx context.Context, objectNames []string) error {
	m.opsTotalCounter.Add(ctx, 1, opRemoveObjects)
	return m.client.RemoveObjects(ctx, objectNames)
}

func addMetrics(client Client, metricProvider metric.MeterProvider) (*metricsClientWrapper, error) {
	meter := metricProvider.Meter("object-storage")

	opsTotalCounter, err := meter.Int64Counter(
		"morodb.object.storage.operations.total",
		metric.WithDescription("Total number of object storage operations"),
	)
	if err != nil {
		return nil, err
	}

	return &metricsClientWrapper{
		client:          client,
		opsTotalCounter: opsTotalCounter,
	}, nil
}
