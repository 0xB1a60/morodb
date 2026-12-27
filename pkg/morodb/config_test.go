package morodb

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func validConfig(t *testing.T) *OpenConfig {
	t.Helper()

	cfg := &OpenConfig{DataDirectory: new(t.TempDir())}
	require.NoError(t, cfg.ApplyDefaults())
	return cfg
}

func TestOpenConfig_ApplyDefaults_AllDefaults(t *testing.T) {
	t.Parallel()

	cfg := &OpenConfig{}
	require.NoError(t, cfg.ApplyDefaults())

	require.NotNil(t, cfg.DataDirectory)
	require.True(t, filepath.IsAbs(*cfg.DataDirectory))
	require.Equal(t, "data", filepath.Base(*cfg.DataDirectory))

	require.Equal(t, &SetRetryConfig{
		Attempts: 50,
		Delay:    100 * time.Millisecond,
		MaxDelay: 5 * time.Second,
	}, cfg.SetRetry)
	require.Equal(t, &SetBatchConfig{
		Interval: 5 * time.Second,
		MaxSize:  128 * 1024 * 1024,
	}, cfg.SetBatch)
	require.Equal(t, &WatcherConfig{
		PullInterval:         5 * time.Second,
		SendTimeout:          5 * time.Second,
		IdleSnapshotInterval: 5 * time.Minute,
	}, cfg.Watcher)
	require.Equal(t, &SnapshotFreezeConfig{ExpireDuration: 15 * time.Minute}, cfg.SnapshotFreeze)
	require.Equal(t, &PeriodicSyncerConfig{Enabled: true, Interval: 10 * time.Minute}, cfg.PeriodicSyncer)
	require.Equal(t, &LocalStorageConfig{
		BlockOpenAllowed:     100,
		ReplayUpkeepInterval: 10 * time.Minute,
	}, cfg.LocalStorage)
	require.Equal(t, &MaintenanceConfig{Enabled: false}, cfg.Maintenance)
}

func TestOpenConfig_ApplyDefaults_DefaultDataDirIsRelativeToCwd(t *testing.T) {
	t.Parallel()

	cwd, err := os.Getwd()
	require.NoError(t, err)

	cfg := &OpenConfig{}
	require.NoError(t, cfg.ApplyDefaults())

	require.Equal(t, filepath.Join(cwd, "data"), *cfg.DataDirectory)
}

func TestOpenConfig_ApplyDefaults_RelativeDataDirBecomesAbsolute(t *testing.T) {
	t.Parallel()

	cwd, err := os.Getwd()
	require.NoError(t, err)

	cfg := &OpenConfig{DataDirectory: new(filepath.Join("some", "rel", "dir"))}
	require.NoError(t, cfg.ApplyDefaults())

	require.Equal(t, filepath.Join(cwd, "some", "rel", "dir"), *cfg.DataDirectory)
}

func TestOpenConfig_ApplyDefaults_AbsoluteDataDirIsKept(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cfg := &OpenConfig{DataDirectory: &dir}
	require.NoError(t, cfg.ApplyDefaults())

	require.Equal(t, dir, *cfg.DataDirectory)
}

func TestOpenConfig_ApplyDefaults_KeepsExplicitValues(t *testing.T) {
	t.Parallel()

	retry := &SetRetryConfig{Attempts: 1, Delay: time.Millisecond, MaxDelay: 2 * time.Millisecond}
	batch := &SetBatchConfig{Interval: 2 * time.Second, MaxSize: 32 * 1024 * 1024}
	watcher := &WatcherConfig{PullInterval: time.Second, SendTimeout: 2 * time.Second, IdleSnapshotInterval: 3 * time.Minute}
	freeze := &SnapshotFreezeConfig{ExpireDuration: 2 * time.Minute}
	syncer := &PeriodicSyncerConfig{Enabled: false, Interval: time.Hour}
	maintenanceCfg := new(validMaintenanceConfig())
	local := &LocalStorageConfig{BlockOpenAllowed: 7, ReplayUpkeepInterval: 3 * time.Minute}

	cfg := &OpenConfig{
		DataDirectory:  new(t.TempDir()),
		SetRetry:       retry,
		SetBatch:       batch,
		Watcher:        watcher,
		SnapshotFreeze: freeze,
		PeriodicSyncer: syncer,
		Maintenance:    maintenanceCfg,
		LocalStorage:   local,
	}
	require.NoError(t, cfg.ApplyDefaults())

	require.Same(t, retry, cfg.SetRetry)
	require.Same(t, batch, cfg.SetBatch)
	require.Same(t, watcher, cfg.Watcher)
	require.Same(t, freeze, cfg.SnapshotFreeze)
	require.Same(t, syncer, cfg.PeriodicSyncer)
	require.Same(t, maintenanceCfg, cfg.Maintenance)
	require.Same(t, local, cfg.LocalStorage)
}

func TestOpenConfig_ApplyDefaults_Idempotent(t *testing.T) {
	t.Parallel()

	cfg := validConfig(t)
	before := *cfg

	require.NoError(t, cfg.ApplyDefaults())

	require.Equal(t, before, *cfg)
}

func TestOpenConfig_Validate_DefaultsAreValid(t *testing.T) {
	t.Parallel()

	require.NoError(t, validConfig(t).Validate())
}

func TestOpenConfig_Validate_DataDirectory(t *testing.T) {
	t.Parallel()

	t.Run("not yet existing directory is fine", func(t *testing.T) {
		cfg := validConfig(t)
		cfg.DataDirectory = new(filepath.Join(t.TempDir(), "does", "not", "exist"))

		require.NoError(t, cfg.Validate())
	})

	t.Run("existing directory is fine", func(t *testing.T) {
		cfg := validConfig(t)
		cfg.DataDirectory = new(t.TempDir())

		require.NoError(t, cfg.Validate())
	})

	t.Run("relative path is rejected", func(t *testing.T) {
		cfg := validConfig(t)
		cfg.DataDirectory = new("relative/dir")

		err := cfg.Validate()
		require.Error(t, err)
		require.ErrorContains(t, err, "not absolute")
	})

	t.Run("regular file is rejected", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))

		cfg := validConfig(t)
		cfg.DataDirectory = &file

		err := cfg.Validate()
		require.Error(t, err)
		require.ErrorContains(t, err, "is not a directory")
	})
}

func TestOpenConfig_Validate_Durations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(c *OpenConfig)
		wantErr string
	}{
		{"set retry delay zero", func(c *OpenConfig) { c.SetRetry.Delay = 0 }, "delay cannot be zero"},
		{"set retry max delay zero", func(c *OpenConfig) { c.SetRetry.MaxDelay = 0 }, "max delay cannot be zero"},
		{"set retry attempts zero", func(c *OpenConfig) { c.SetRetry.Attempts = 0 }, "set retry attempts cannot be zero"},
		{"set retry delay negative", func(c *OpenConfig) { c.SetRetry.Delay = -1 }, "delay cannot be negative"},
		{"watcher pull interval negative", func(c *OpenConfig) { c.Watcher.PullInterval = -1 }, "watcher pull interval cannot be negative"},
		{"periodic syncer negative interval", func(c *OpenConfig) { c.PeriodicSyncer = &PeriodicSyncerConfig{Enabled: true, Interval: -1} }, "periodic syncer interval cannot be negative"},
		{"set batch interval zero", func(c *OpenConfig) { c.SetBatch.Interval = 0 }, "set batch interval cannot be zero"},
		{"set batch interval below a second", func(c *OpenConfig) { c.SetBatch.Interval = 999 * time.Millisecond }, "set batch interval should not be less than"},
		{"watcher pull interval zero", func(c *OpenConfig) { c.Watcher.PullInterval = 0 }, "watcher pull interval cannot be zero"},
		{"watcher send timeout zero", func(c *OpenConfig) { c.Watcher.SendTimeout = 0 }, "watcher send timeout cannot be zero"},
		{"watcher send timeout below a second", func(c *OpenConfig) { c.Watcher.SendTimeout = 999 * time.Millisecond }, "watcher send timeout should not be less than"},
		{"watcher idle snapshot interval zero", func(c *OpenConfig) { c.Watcher.IdleSnapshotInterval = 0 }, "watcher idle snapshot interval cannot be zero"},
		{"watcher idle snapshot interval negative", func(c *OpenConfig) { c.Watcher.IdleSnapshotInterval = -1 }, "watcher idle snapshot interval cannot be negative"},
		{"watcher idle snapshot interval below a minute", func(c *OpenConfig) { c.Watcher.IdleSnapshotInterval = 59 * time.Second }, "watcher idle snapshot interval should not be less than 1m0s"},
		{"snapshot freeze expire zero", func(c *OpenConfig) { c.SnapshotFreeze.ExpireDuration = 0 }, "snapshot freeze expire duration cannot be zero"},
		{"snapshot freeze expire below a minute", func(c *OpenConfig) { c.SnapshotFreeze.ExpireDuration = 59 * time.Second }, "snapshot freeze expire duration should not be less than"},
		{"replay upkeep interval zero", func(c *OpenConfig) { c.LocalStorage.ReplayUpkeepInterval = 0 }, "local storage replay upkeep interval cannot be zero"},
		{"replay upkeep interval below a minute", func(c *OpenConfig) { c.LocalStorage.ReplayUpkeepInterval = 59 * time.Second }, "local storage replay upkeep interval should not be less than"},
		{"periodic syncer enabled without interval", func(c *OpenConfig) { c.PeriodicSyncer = &PeriodicSyncerConfig{Enabled: true} }, "periodic syncer is enabled"},
		{"set batch max size below 16MB", func(c *OpenConfig) { c.SetBatch.MaxSize = 16*1024*1024 - 1 }, "set batch max size"},
		{"block open allowed zero", func(c *OpenConfig) { c.LocalStorage.BlockOpenAllowed = 0 }, "block open allowed must not be zero"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validConfig(t)
			tt.mutate(cfg)

			err := cfg.Validate()
			require.Error(t, err)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestOpenConfig_Validate_Boundaries(t *testing.T) {
	t.Parallel()

	cfg := validConfig(t)
	cfg.SetBatch.Interval = time.Second
	cfg.SetBatch.MaxSize = 16 * 1024 * 1024
	cfg.Watcher.SendTimeout = time.Second
	cfg.Watcher.IdleSnapshotInterval = time.Minute
	cfg.SnapshotFreeze.ExpireDuration = time.Minute
	cfg.LocalStorage.ReplayUpkeepInterval = time.Minute
	cfg.LocalStorage.BlockOpenAllowed = 1

	require.NoError(t, cfg.Validate())
}

func TestOpenConfig_Validate_DisabledPeriodicSyncerMayHaveZeroInterval(t *testing.T) {
	t.Parallel()

	cfg := validConfig(t)
	cfg.PeriodicSyncer = &PeriodicSyncerConfig{Enabled: false}

	require.NoError(t, cfg.Validate())
}

func validMaintenanceConfig() MaintenanceConfig {
	return MaintenanceConfig{
		Enabled:                   true,
		MinSize:                   64 * 1024 * 1024,
		BlockSize:                 128 * 1024 * 1024,
		CompactionInterval:        5 * time.Minute,
		GarbageCollectionInterval: time.Hour,
	}
}

func TestOpenConfig_Validate_Maintenance(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(c *MaintenanceConfig)
		wantErr string
	}{
		{"boundaries", func(*MaintenanceConfig) {}, ""},
		{"disabled is not validated", func(c *MaintenanceConfig) { *c = MaintenanceConfig{} }, ""},
		{"enabled without values", func(c *MaintenanceConfig) { *c = MaintenanceConfig{Enabled: true} }, "maintenance min size should be at least 64MB"},
		{"min size too small", func(c *MaintenanceConfig) { c.MinSize-- }, "maintenance min size should be at least 64MB"},
		{"block size too small", func(c *MaintenanceConfig) { c.BlockSize-- }, "maintenance block size should be at least 128MB"},
		{"compaction interval zero", func(c *MaintenanceConfig) { c.CompactionInterval = 0 }, "maintenance compaction interval should not be less than 5m0s"},
		{"compaction interval too short", func(c *MaintenanceConfig) { c.CompactionInterval-- }, "maintenance compaction interval should not be less than 5m0s"},
		{"garbage collection interval zero", func(c *MaintenanceConfig) { c.GarbageCollectionInterval = 0 }, "maintenance garbage collection interval should not be less than 1h0m0s"},
		{"garbage collection interval too short", func(c *MaintenanceConfig) { c.GarbageCollectionInterval-- }, "maintenance garbage collection interval should not be less than 1h0m0s"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			maintenanceCfg := validMaintenanceConfig()
			tt.mutate(&maintenanceCfg)

			cfg := validConfig(t)
			cfg.Maintenance = &maintenanceCfg

			err := cfg.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestOpenOptions_ApplyToConfig(t *testing.T) {
	t.Parallel()

	var cfg OpenConfig

	WithDataDirectory("/some/dir")(&cfg)
	require.Equal(t, "/some/dir", *cfg.DataDirectory)

	retry := SetRetryConfig{Attempts: 3, Delay: time.Second, MaxDelay: 2 * time.Second}
	WithSetRetry(retry)(&cfg)
	require.Equal(t, retry, *cfg.SetRetry)

	batch := SetBatchConfig{Interval: 3 * time.Second, MaxSize: 99}
	WithSetBatchConfig(batch)(&cfg)
	require.Equal(t, batch, *cfg.SetBatch)

	watcher := WatcherConfig{PullInterval: time.Second, SendTimeout: 2 * time.Second, IdleSnapshotInterval: 3 * time.Minute}
	WithWatcher(watcher)(&cfg)
	require.Equal(t, watcher, *cfg.Watcher)

	freeze := SnapshotFreezeConfig{ExpireDuration: 5 * time.Minute}
	WithSnapshotFreeze(freeze)(&cfg)
	require.Equal(t, freeze, *cfg.SnapshotFreeze)

	syncer := PeriodicSyncerConfig{Enabled: true, Interval: time.Hour}
	WithPeriodicSyncer(syncer)(&cfg)
	require.Equal(t, syncer, *cfg.PeriodicSyncer)

	maintenanceCfg := validMaintenanceConfig()
	WithMaintenance(maintenanceCfg)(&cfg)
	require.Equal(t, maintenanceCfg, *cfg.Maintenance)

	local := LocalStorageConfig{BlockOpenAllowed: 5, ReplayUpkeepInterval: time.Hour}
	WithLocalStorage(local)(&cfg)
	require.Equal(t, local, *cfg.LocalStorage)

	WithMitigation(MitigationConfig{MinioFamilyGapList: new(true)})(&cfg)
	require.NotNil(t, cfg.Mitigation.MinioFamilyGapList)
	require.True(t, *cfg.Mitigation.MinioFamilyGapList)
}

func TestOpenOptions_LastWins(t *testing.T) {
	t.Parallel()

	var cfg OpenConfig
	for _, opt := range []OpenOption{WithDataDirectory("/first"), WithDataDirectory("/second")} {
		opt(&cfg)
	}

	require.Equal(t, "/second", *cfg.DataDirectory)
}

func TestOpenOptions_StoreCopyOfConfig(t *testing.T) {
	t.Parallel()

	retry := SetRetryConfig{Attempts: 1}
	var cfg OpenConfig
	WithSetRetry(retry)(&cfg)

	retry.Attempts = 99

	require.EqualValues(t, 1, cfg.SetRetry.Attempts)
}

func TestOpenOptions_DoNotTouchOtherFields(t *testing.T) {
	t.Parallel()

	var cfg OpenConfig
	WithWatcher(WatcherConfig{PullInterval: time.Second, SendTimeout: time.Second})(&cfg)

	require.Nil(t, cfg.DataDirectory)
	require.Nil(t, cfg.SetRetry)
	require.Nil(t, cfg.SetBatch)
	require.Nil(t, cfg.SnapshotFreeze)
	require.Nil(t, cfg.PeriodicSyncer)
	require.Nil(t, cfg.Maintenance)
	require.Nil(t, cfg.LocalStorage)
	require.Nil(t, cfg.Mitigation.MinioFamilyGapList)
}

func TestOpen_RejectsInvalidConfig(t *testing.T) {
	t.Parallel()

	_, err := Open(t.Context(), ObjectStorageConfig{},
		WithDataDirectory(t.TempDir()),
		WithSetBatchConfig(SetBatchConfig{Interval: time.Second, MaxSize: 1}))

	require.Error(t, err)
	require.ErrorContains(t, err, "validating config")
}

func TestOpen_RejectsFileAsDataDirectory(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))

	_, err := Open(t.Context(), ObjectStorageConfig{}, WithDataDirectory(file))

	require.Error(t, err)
	require.ErrorContains(t, err, "is not a directory")
}

func TestOpen_DataDirectoryWithSpecialCharacters(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"it's", "a?b", "a#b", "a%20b", "a b"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), name)

			db, err := Open(t.Context(), ObjectStorageConfig{},
				WithDataDirectory(dir),
				withCustomObjectStorageClient(NewMemoryObjectStorage(false)))
			if runtime.GOOS == "windows" && strings.Contains(name, "?") {
				// not allowed in a file name on Windows
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			defer func() {
				require.NoError(t, db.Close(context.Background()))
			}()

			_, err = db.SetKVs(t.Context(), []types.KVSet{
				{Keyspace: "default", Key: "key", Value: toJson(t, map[string]any{"k": "v"})},
			})
			require.NoError(t, err)

			kvs, err := db.GetKVs(t.Context(), []types.KVGet{{Keyspace: "default", Key: "key"}})
			require.NoError(t, err)
			require.Len(t, kvs, 1)

			require.FileExists(t, filepath.Join(dir, "replay.log"))
		})
	}
}

// A max delay below the delay is accepted, the retry library then caps every delay at the max delay,
// so the configured delay is silently ignored.
func TestOpenConfig_Validate_MaxDelayBelowDelay(t *testing.T) {
	t.Parallel()

	cfg := validConfig(t)
	cfg.SetRetry.Delay = time.Second
	cfg.SetRetry.MaxDelay = time.Millisecond

	require.Error(t, cfg.Validate(), "a max delay below the delay must be rejected")
}

// An empty data directory becomes the working directory through filepath.Abs(""),
// so the database files are silently written next to the binary.
func TestOpenConfig_Validate_EmptyDataDirectoryIsRejected(t *testing.T) {
	t.Parallel()

	cfg := &OpenConfig{DataDirectory: new("")}
	require.NoError(t, cfg.ApplyDefaults())
	require.Error(t, cfg.Validate(), "data directory resolved to %s", *cfg.DataDirectory)
}

// A single set is capped at 512 MiB, but the batch size has no upper bound, so batched sets
// can be merged into one write far above the limit every direct SetKVs call is held to.
func TestOpenConfig_Validate_SetBatchMaxSizeAboveRequestLimitIsRejected(t *testing.T) {
	t.Parallel()

	cfg := validConfig(t)
	cfg.SetBatch.MaxSize = 1 << 30
	require.Error(t, cfg.Validate())
}
