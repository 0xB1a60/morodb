package storage

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/metric"
)

type metrics struct {
	readCounter  metric.Int64Counter
	writeCounter metric.Int64Counter
}

func newMetrics(metricProvider metric.MeterProvider) (*metrics, error) {
	meter := metricProvider.Meter("changelog.storage")

	readCounter, err := meter.Int64Counter(
		"morodb.log.read",
		metric.WithDescription("Total number of times where log was read"),
	)
	if err != nil {
		return nil, fmt.Errorf("registering log.read counter: %w", err)
	}

	writeCounter, err := meter.Int64Counter(
		"morodb.log.write",
		metric.WithDescription("Total number of times where log was written"),
	)
	if err != nil {
		return nil, fmt.Errorf("registering log.write counter: %w", err)
	}

	return &metrics{
		readCounter:  readCounter,
		writeCounter: writeCounter,
	}, nil
}

func (m *metrics) markRead(ctx context.Context) {
	m.readCounter.Add(ctx, 1)
}

func (m *metrics) markWrite(ctx context.Context) {
	m.writeCounter.Add(ctx, 1)
}
