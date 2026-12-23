package maintenance

import (
	"context"
	"fmt"
	"log"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/0xB1a60/morodb/internal/locker"
)

type metrics struct {
	activeType *atomic.Pointer[locker.MaintenanceType]
}

func newMetrics(metricProvider metric.MeterProvider) (*metrics, error) {
	meter := metricProvider.Meter("maintenance")

	activeType := &atomic.Pointer[locker.MaintenanceType]{}

	_, err := meter.Int64ObservableGauge(
		"morodb.maintenance.active",
		metric.WithInt64Callback(func(ctx context.Context, o metric.Int64Observer) error {
			if current := activeType.Load(); current != nil {
				o.Observe(1,
					metric.WithAttributes(attribute.String("type", string(*current))))
			}
			return nil
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("creating maintenance active gauge: %w", err)
	}

	return &metrics{
		activeType: activeType,
	}, nil
}

func (m *metrics) setMaintenanceActive(t locker.MaintenanceType) func() {
	active := &t
	if swapped := m.activeType.CompareAndSwap(nil, active); !swapped {
		log.Panicf("BUG: trying to start %s maintenance but %s is active", t, *m.activeType.Load())
	}

	return func() {
		if swapped := m.activeType.CompareAndSwap(active, nil); !swapped {
			log.Panicf("BUG: trying to end %s maintenance but it is not active", t)
		}
	}
}
