package block

import (
	"context"
	"fmt"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/primitive"
)

type blockMetric struct {
	Version uint64
	Blocks  []storage.BlockFile
}

type loadedBlockKey struct {
	Keyspace string
	Name     string
	Version  uint64
}

// blockReadCounters maps a block name to its read count
type blockReadCounters = primitive.SyncMap[string, *atomic.Int64]

type metrics struct {
	blocks atomic.Pointer[blockMetric]

	readCounter primitive.SyncMap[uint64, *blockReadCounters]

	loaded primitive.SyncMap[loadedBlockKey, bool]
}

func newMetrics(metricProvider metric.MeterProvider) (*metrics, error) {
	meter := metricProvider.Meter("block")

	m := &metrics{
		blocks:      atomic.Pointer[blockMetric]{},
		readCounter: primitive.SyncMap[uint64, *blockReadCounters]{},
		loaded:      primitive.SyncMap[loadedBlockKey, bool]{},
	}

	_, err := meter.Int64ObservableCounter("morodb.blocks.reads",
		metric.WithDescription("Blocks read counter"),
		metric.WithInt64Callback(m.observeReads))
	if err != nil {
		return nil, fmt.Errorf("registering block reads counter: %w", err)
	}

	_, err = meter.Int64ObservableGauge(
		"morodb.blocks.loaded",
		metric.WithDescription("Whether the block is loaded (1) or not (0)"),
		metric.WithInt64Callback(m.observeLoaded),
	)
	if err != nil {
		return nil, fmt.Errorf("registering block loaded gauge: %w", err)
	}
	return m, nil
}

func (m *metrics) observeReads(_ context.Context, o metric.Int64Observer) error {
	bm := m.blocks.Load()
	if bm == nil {
		return nil
	}

	// drop every older version, the version can jump by more than one
	m.readCounter.Range(func(version uint64, _ *blockReadCounters) bool {
		if version < bm.Version {
			m.readCounter.Delete(version)
		}
		return true
	})

	readCount := map[string]int64{}
	if inner, ok := m.readCounter.Load(bm.Version); ok {
		inner.Range(func(key string, value *atomic.Int64) bool {
			readCount[key] = value.Load()
			return true
		})
	}

	for _, block := range bm.Blocks {
		attrs := []attribute.KeyValue{
			attribute.String("keyspace", block.Keyspace),
			attribute.String("name", block.Name),
			attribute.String("keyspace_path", block.KeyspacePath),
			attribute.String("checksum", block.Checksum),
			attribute.Bool("has_index", block.IndexChecksum != nil),
			attribute.Int64("count", int64(block.Count)),
			attribute.Int64("expiring_count", int64(block.ExpiringCount)),
			attribute.String("low", block.Low),
			attribute.String("high", block.High),
			attribute.Int64("version", int64(bm.Version)),
		}
		if block.IndexChecksum != nil {
			attrs = append(attrs, attribute.String("index_checksum", *block.IndexChecksum))
		}
		o.Observe(readCount[block.Name], metric.WithAttributes(attrs...))
	}
	return nil
}

func (m *metrics) observeLoaded(_ context.Context, o metric.Int64Observer) error {
	m.loaded.Range(func(key loadedBlockKey, isLoaded bool) bool {
		var v int64
		if isLoaded {
			v = 1
		}

		attrs := metric.WithAttributes(
			attribute.String("keyspace", key.Keyspace),
			attribute.String("name", key.Name),
			attribute.Int64("version", int64(key.Version)),
		)
		o.Observe(v, attrs)
		return true
	})
	return nil
}

func (m *metrics) setBlockMetrics(bm blockMetric) {
	m.blocks.Store(&bm)
}

func (m *metrics) markRead(version uint64, name string) {
	inner, ok := m.readCounter.Load(version)
	if !ok {
		inner, _ = m.readCounter.LoadOrStore(version, &blockReadCounters{})
	}

	counter, ok := inner.Load(name)
	if !ok {
		counter, _ = inner.LoadOrStore(name, &atomic.Int64{})
	}
	counter.Add(1)
}

func (m *metrics) setLoaded(keyspace string, name string, version uint64, loaded bool) {
	kn := loadedBlockKey{
		Keyspace: keyspace,
		Name:     name,
		Version:  version,
	}

	if loaded {
		m.loaded.Store(kn, true)
	} else {
		m.loaded.Delete(kn)
	}
}
