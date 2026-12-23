package changelog

import (
	"context"
	"fmt"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type metrics struct {
	changelog *atomic.Pointer[StorageMetadata]

	listGapCounter metric.Int64Counter
}

func newMetrics(metricProvider metric.MeterProvider) (*metrics, error) {
	meter := metricProvider.Meter("changelog")

	currentVersionG, err := meter.Int64ObservableGauge("morodb.version.current",
		metric.WithDescription("Current version"))
	if err != nil {
		return nil, fmt.Errorf("registering version gauge: %w", err)
	}

	lowVersionG, err := meter.Int64ObservableGauge("morodb.version.low",
		metric.WithDescription("Low version"))
	if err != nil {
		return nil, fmt.Errorf("registering low_version gauge: %w", err)
	}

	blockVersionG, err := meter.Int64ObservableGauge("morodb.version.block",
		metric.WithDescription("Block version"))
	if err != nil {
		return nil, fmt.Errorf("registering block_version gauge: %w", err)
	}

	settingsG, err := meter.Int64ObservableGauge("morodb.settings.info",
		metric.WithDescription("Database settings"))
	if err != nil {
		return nil, fmt.Errorf("registering settings gauge: %w", err)
	}

	changelog := &atomic.Pointer[StorageMetadata]{}

	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		sm := changelog.Load()
		if sm == nil {
			return nil
		}

		o.ObserveInt64(currentVersionG, int64(sm.Version))
		o.ObserveInt64(lowVersionG, int64(sm.LowVersion))
		o.ObserveInt64(blockVersionG, int64(sm.BlockVersion))

		settingsAttr := []attribute.KeyValue{
			attribute.Bool("compression", sm.Settings.Compression),
			attribute.Bool("block_index", sm.Settings.BlockIndex),
		}

		if sm.NextSettingsCompression != nil {
			settingsAttr = append(settingsAttr,
				attribute.Bool("next_compression", *sm.NextSettingsCompression))
		}

		if sm.NextSettingsBlockIndex != nil {
			settingsAttr = append(settingsAttr,
				attribute.Bool("next_block_index", *sm.NextSettingsBlockIndex))
		}

		o.ObserveInt64(settingsG, 1, metric.WithAttributes(settingsAttr...))
		return nil
	}, currentVersionG, lowVersionG, blockVersionG, settingsG)
	if err != nil {
		return nil, fmt.Errorf("registering meter callback: %w", err)
	}

	listGapCounter, err := meter.Int64Counter(
		"morodb.listgap",
		metric.WithDescription("Total number of keys with gaps returned when listing"),
	)
	if err != nil {
		return nil, fmt.Errorf("registering listgap counter: %w", err)
	}

	return &metrics{
		changelog:      changelog,
		listGapCounter: listGapCounter,
	}, nil
}

func (m *metrics) setChangelog(value StorageMetadata) {
	m.changelog.Store(&value)
}

func (m *metrics) markListGapOccurrence(ctx context.Context) {
	m.listGapCounter.Add(ctx, 1)
}
