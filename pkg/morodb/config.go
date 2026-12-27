package morodb

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type ObjectStorageConfig struct {
	Type objectstorage.Type

	Endpoint string
	Region   string

	AccessKeyId     string
	SecretAccessKey string

	BucketName string

	UsePathStyle bool
}

type SetRetryConfig struct {
	Attempts uint

	Delay    time.Duration
	MaxDelay time.Duration
}

type SetBatchConfig struct {
	Interval time.Duration
	MaxSize  int
}

type WatcherConfig struct {
	PullInterval         time.Duration
	SendTimeout          time.Duration
	IdleSnapshotInterval time.Duration
}

type SnapshotFreezeConfig struct {
	ExpireDuration time.Duration
}

type PeriodicSyncerConfig struct {
	Enabled  bool
	Interval time.Duration
}

// MaintenanceConfig configures the background maintenance: compaction, garbage collection, and the removal of the
// locks left behind by instances that are gone. At least one of the instances sharing a bucket must have it enabled.
type MaintenanceConfig struct {
	Enabled bool

	// MinSize is the size of the changelogs in bytes below which a compaction is skipped, at least 64MB
	MinSize int64
	// BlockSize is the target size of a block in bytes, at least 128MB
	BlockSize int64

	// CompactionInterval is at least 5 minutes
	CompactionInterval time.Duration
	// GarbageCollectionInterval is the longest time between two garbage collections, as one also runs after every
	// compaction that was not skipped. It is at least 1 hour
	GarbageCollectionInterval time.Duration
}

type LocalStorageConfig struct {
	BlockOpenAllowed uint32

	ReplayUpkeepInterval time.Duration
}

type MitigationConfig struct {
	MinioFamilyGapList *bool
}

type OpenConfig struct {
	DataDirectory *string

	SetRetry *SetRetryConfig
	SetBatch *SetBatchConfig

	Watcher        *WatcherConfig
	SnapshotFreeze *SnapshotFreezeConfig

	PeriodicSyncer *PeriodicSyncerConfig

	Maintenance *MaintenanceConfig

	LocalStorage *LocalStorageConfig

	Mitigation MitigationConfig

	// used for testing
	customObjectStorageClient objectstorage.Client
	customMetricProvider      metric.MeterProvider
	// disables Validate, so that tests can use custom values that it rejects
	customSkipConfigValidation bool
}

func (o *OpenConfig) ApplyDefaults() error {
	dataDir := "data"
	if o.DataDirectory != nil {
		dataDir = *o.DataDirectory
	}

	// an empty data dir is left as is, so Validate rejects it instead of resolving it to the working directory
	if dataDir != "" && !filepath.IsAbs(dataDir) {
		abs, err := filepath.Abs(dataDir)
		if err != nil {
			return fmt.Errorf("getting abs path for data dir (%s): %w", dataDir, err)
		}
		dataDir = abs
	}
	o.DataDirectory = &dataDir

	if o.SetRetry == nil {
		o.SetRetry = &SetRetryConfig{
			Attempts: 50,
			Delay:    100 * time.Millisecond,
			MaxDelay: 5 * time.Second,
		}
	}

	if o.SetBatch == nil {
		o.SetBatch = &SetBatchConfig{
			Interval: 5 * time.Second,
			MaxSize:  128 * 1024 * 1024, // 128MB
		}
	}

	if o.Watcher == nil {
		o.Watcher = &WatcherConfig{
			PullInterval:         5 * time.Second,
			SendTimeout:          5 * time.Second,
			IdleSnapshotInterval: 5 * time.Minute,
		}
	}

	if o.SnapshotFreeze == nil {
		o.SnapshotFreeze = &SnapshotFreezeConfig{
			ExpireDuration: 15 * time.Minute,
		}
	}

	if o.PeriodicSyncer == nil {
		o.PeriodicSyncer = &PeriodicSyncerConfig{
			Enabled:  true,
			Interval: 10 * time.Minute,
		}
	}

	if o.Maintenance == nil {
		o.Maintenance = &MaintenanceConfig{
			Enabled: false,
		}
	}

	if o.LocalStorage == nil {
		o.LocalStorage = &LocalStorageConfig{
			BlockOpenAllowed:     100,
			ReplayUpkeepInterval: 10 * time.Minute,
		}
	}
	return nil
}

func (o *OpenConfig) Validate() error {
	if err := validateDataDir(*o.DataDirectory); err != nil {
		return err
	}

	// a slice and not a map, so the first invalid duration is always the one reported
	durations := []struct {
		name    string
		current time.Duration
		min     time.Duration
	}{
		{name: "delay", current: o.SetRetry.Delay},
		{name: "max delay", current: o.SetRetry.MaxDelay},
		{name: "set batch interval", current: o.SetBatch.Interval, min: time.Second},
		{name: "watcher pull interval", current: o.Watcher.PullInterval},
		{name: "watcher send timeout", current: o.Watcher.SendTimeout, min: time.Second},
		{name: "watcher idle snapshot interval", current: o.Watcher.IdleSnapshotInterval, min: time.Minute},
		{name: "snapshot freeze expire duration", current: o.SnapshotFreeze.ExpireDuration, min: time.Minute},
		{name: "local storage replay upkeep interval", current: o.LocalStorage.ReplayUpkeepInterval, min: time.Minute},
	}

	for _, duration := range durations {
		if duration.current == 0 {
			return fmt.Errorf("%s cannot be zero", duration.name)
		}

		if duration.current < 0 {
			return fmt.Errorf("%s cannot be negative", duration.name)
		}

		if duration.min != 0 && duration.current < duration.min {
			return fmt.Errorf("%s should not be less than %s", duration.name, duration.min)
		}
	}

	if o.SetRetry.MaxDelay < o.SetRetry.Delay {
		return fmt.Errorf("max delay (%s) should not be less than delay (%s)", o.SetRetry.MaxDelay, o.SetRetry.Delay)
	}

	if o.PeriodicSyncer.Enabled {
		if o.PeriodicSyncer.Interval == 0 {
			return fmt.Errorf("periodic syncer is enabled but interval for it is not set")
		}

		if o.PeriodicSyncer.Interval < 0 {
			return fmt.Errorf("periodic syncer interval cannot be negative")
		}
	}

	if o.Maintenance.Enabled {
		if err := o.Maintenance.validate(); err != nil {
			return err
		}
	}

	// zero means retrying forever
	if o.SetRetry.Attempts == 0 {
		return fmt.Errorf("set retry attempts cannot be zero")
	}

	const minSetBatchSize = 16 * 1024 * 1024 // 16 MB

	if o.SetBatch.MaxSize < minSetBatchSize {
		return fmt.Errorf("set batch max size should not be less than %d", minSetBatchSize)
	}

	if o.SetBatch.MaxSize > types.MaxSetRequestSize {
		return fmt.Errorf("set batch max size should not be more than %d", types.MaxSetRequestSize)
	}

	if o.LocalStorage.BlockOpenAllowed == 0 {
		return fmt.Errorf("block open allowed must not be zero")
	}
	return nil
}

func (m *MaintenanceConfig) validate() error {
	const minMinSize = 64 * 1024 * 1024 // 64MB
	if m.MinSize < minMinSize {
		return fmt.Errorf("maintenance min size should be at least 64MB")
	}

	const minBlockSize = 128 * 1024 * 1024 // 128MB
	if m.BlockSize < minBlockSize {
		return fmt.Errorf("maintenance block size should be at least 128MB")
	}

	const minCompactionInterval = 5 * time.Minute
	if m.CompactionInterval < minCompactionInterval {
		return fmt.Errorf("maintenance compaction interval should not be less than %s", minCompactionInterval)
	}

	const minGarbageCollectionInterval = time.Hour
	if m.GarbageCollectionInterval < minGarbageCollectionInterval {
		return fmt.Errorf("maintenance garbage collection interval should not be less than %s", minGarbageCollectionInterval)
	}
	return nil
}

func validateDataDir(value string) error {
	if value == "" {
		return fmt.Errorf("data dir cannot be empty")
	}

	if !filepath.IsAbs(value) {
		return fmt.Errorf("data dir is not absolute: %s", value)
	}

	info, err := os.Stat(value)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("checking %s: %w", value, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", value)
	}
	return nil
}

type OpenOption func(*OpenConfig)

func WithDataDirectory(directory string) OpenOption {
	return func(o *OpenConfig) {
		o.DataDirectory = &directory
	}
}

func WithSetRetry(cfg SetRetryConfig) OpenOption {
	return func(o *OpenConfig) {
		o.SetRetry = &cfg
	}
}

func WithSetBatchConfig(cfg SetBatchConfig) OpenOption {
	return func(o *OpenConfig) {
		o.SetBatch = &cfg
	}
}

func WithWatcher(cfg WatcherConfig) OpenOption {
	return func(o *OpenConfig) {
		o.Watcher = &cfg
	}
}

func WithSnapshotFreeze(cfg SnapshotFreezeConfig) OpenOption {
	return func(o *OpenConfig) {
		o.SnapshotFreeze = &cfg
	}
}

func WithPeriodicSyncer(cfg PeriodicSyncerConfig) OpenOption {
	return func(o *OpenConfig) {
		o.PeriodicSyncer = &cfg
	}
}

func WithMaintenance(cfg MaintenanceConfig) OpenOption {
	return func(o *OpenConfig) {
		o.Maintenance = &cfg
	}
}

func WithLocalStorage(cfg LocalStorageConfig) OpenOption {
	return func(o *OpenConfig) {
		o.LocalStorage = &cfg
	}
}

func WithMitigation(cfg MitigationConfig) OpenOption {
	return func(o *OpenConfig) {
		o.Mitigation = cfg
	}
}

// used for testing
func withCustomObjectStorageClient(client objectstorage.Client) OpenOption {
	return func(o *OpenConfig) {
		o.customObjectStorageClient = client
	}
}

func withCustomMetricProvider(metricProvider metric.MeterProvider) OpenOption {
	return func(o *OpenConfig) {
		o.customMetricProvider = metricProvider
	}
}

func withCustomSkipConfigValidation() OpenOption {
	return func(o *OpenConfig) {
		o.customSkipConfigValidation = true
	}
}
