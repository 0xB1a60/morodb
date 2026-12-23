package locker

import (
	"context"
	"fmt"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type metrics struct {
	watcherVersion        *atomic.Int64
	snapshotFreezeVersion *atomic.Int64
}

func newMetrics(lockerId string, metricProvider metric.MeterProvider) (*metrics, error) {
	meter := metricProvider.Meter("locker")

	attrs := metric.WithAttributes(
		attribute.String("lockerId", lockerId),
	)

	snapshotFreezeVersion := &atomic.Int64{}
	_, err := meter.Int64ObservableGauge(
		"morodb.snapshot.freeze.low_version",
		metric.WithDescription("Lowest version held by this instance"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			raw := snapshotFreezeVersion.Load()
			if raw == 0 {
				return nil
			}
			o.Observe(raw, attrs)
			return nil
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("creating snapshot freeze low version gauge: %w", err)
	}

	watcherVersion := &atomic.Int64{}
	_, err = meter.Int64ObservableGauge(
		"morodb.watcher.low_version",
		metric.WithDescription("Lowest version held by this instance"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			raw := watcherVersion.Load()
			if raw == 0 {
				return nil
			}
			o.Observe(raw, attrs)
			return nil
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("creating watcher low version gauge: %w", err)
	}

	return &metrics{
		watcherVersion:        watcherVersion,
		snapshotFreezeVersion: snapshotFreezeVersion,
	}, nil
}

func (m *metrics) setWatcherVersion(version int64) {
	m.watcherVersion.Store(version)
}

func (m *metrics) setSnapshotFreezeVersion(version int64) {
	m.snapshotFreezeVersion.Store(version)
}
