package main

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/caarlos0/env/v11"
	_ "github.com/joho/godotenv/autoload"

	"github.com/0xB1a60/morodb/internal/objectstorage"
)

type HttpConfig struct {
	Enabled bool `env:"ENABLED" envDefault:"true"`

	SwaggerDocsEnabled bool `env:"SWAGGER_DOCS_ENABLED" envDefault:"true"`
	McpEnabled         bool `env:"MCP_ENABLED" envDefault:"true"`
	UIEnabled          bool `env:"UI_ENABLED" envDefault:"true"`

	Port int `env:"PORT" envDefault:"8080"`
}

type GrpcConfig struct {
	Enabled bool `env:"ENABLED" envDefault:"true"`

	Port int `env:"PORT" envDefault:"50051"`
}

type ObjectStorageConfig struct {
	Type objectstorage.Type `env:"TYPE,required"`

	Endpoint string `env:"ENDPOINT,required"`
	Region   string `env:"REGION,required"`

	AccessKeyId     string `env:"ACCESS_KEY_ID,required"`
	SecretAccessKey string `env:"SECRET_ACCESS_KEY,required"`

	BucketName string `env:"BUCKET_NAME,required"`

	UsePathStyle bool `env:"USE_PATH_STYLE"`
}

type SetRetryConfig struct {
	Attempts uint `env:"ATTEMPTS" envDefault:"50"`

	Delay    time.Duration `env:"DELAY" envDefault:"100ms"`
	MaxDelay time.Duration `env:"MAX_DELAY" envDefault:"5s"`
}

type SetBatchConfig struct {
	Interval time.Duration `env:"INTERVAL" envDefault:"5s"`
	MaxSize  int           `env:"MAX_SIZE" envDefault:"134217728"` // 128MB
}

type WatcherConfig struct {
	PullInterval         time.Duration `env:"PULL_INTERVAL" envDefault:"5s"`
	SendTimeout          time.Duration `env:"SEND_TIMEOUT" envDefault:"5s"`
	IdleSnapshotInterval time.Duration `env:"IDLE_SNAPSHOT_INTERVAL" envDefault:"5m"`
}

type SnapshotFreezeConfig struct {
	ExpireDuration time.Duration `env:"EXPIRE_DURATION" envDefault:"15m"`
}

type PeriodicSyncerConfig struct {
	Enabled  bool          `env:"ENABLED" envDefault:"true"`
	Interval time.Duration `env:"INTERVAL" envDefault:"10m"`
}

type LocalStorageConfig struct {
	BlockOpenAllowed uint32 `env:"BLOCK_OPEN_ALLOWED" envDefault:"100"`

	ReplayUpkeepInterval time.Duration `env:"REPLAY_UPKEEP_INTERVAL" envDefault:"10m"`
}

type MaintenanceConfig struct {
	Enabled bool `env:"ENABLED" envDefault:"false"`

	MinSize   int64 `env:"MIN_SIZE" envDefault:"536870912"`    // 512 MB
	BlockSize int64 `env:"BLOCK_SIZE" envDefault:"1073741824"` // 1 GB

	BlockInterval               time.Duration `env:"BLOCK_INTERVAL" envDefault:"15m"`
	GarbageCollectorMaxInterval time.Duration `env:"GARBAGE_COLLECTOR_MAX_INTERVAL" envDefault:"12h"`
}

type MitigationConfig struct {
	MinioFamilyGapList *bool `env:"MINIO_FAMILY_GAP_LIST"`
}

type Config struct {
	LogLevel slog.Level `env:"LOG_LEVEL" envDefault:"info"`

	DataDir string `env:"DATA_DIR" envDefault:"data"`

	Http HttpConfig `envPrefix:"HTTP_"`
	Grpc GrpcConfig `envPrefix:"GRPC_"`

	ObjectStorage  ObjectStorageConfig  `envPrefix:"OBJECT_STORAGE_"`
	SetRetry       SetRetryConfig       `envPrefix:"SET_RETRY_"`
	SetBatch       SetBatchConfig       `envPrefix:"SET_BATCH_"`
	Watcher        WatcherConfig        `envPrefix:"WATCHER_"`
	SnapshotFreeze SnapshotFreezeConfig `envPrefix:"SNAPSHOT_FREEZE_"`
	PeriodicSyncer PeriodicSyncerConfig `envPrefix:"PERIODIC_SYNCER_"`
	LocalStorage   LocalStorageConfig   `envPrefix:"LOCAL_STORAGE_"`
	Maintenance    MaintenanceConfig    `envPrefix:"MAINTENANCE_"`
	Mitigation     MitigationConfig     `envPrefix:"MITIGATION_"`
}

func loadConfig() (*Config, error) {
	cfg, err := env.ParseAsWithOptions[Config](env.Options{
		Prefix: "MORODB_",
	})
	if err != nil {
		return nil, err
	}

	if cfg.Maintenance.Enabled {
		if cfg.Maintenance.BlockInterval < 15*time.Minute {
			return nil, fmt.Errorf("maintenance block interval must be >= 15m, got %s", cfg.Maintenance.BlockInterval)
		}

		if cfg.Maintenance.GarbageCollectorMaxInterval < time.Hour {
			return nil, fmt.Errorf("maintenance garbage collector max interval must be >= 1h, got %s", cfg.Maintenance.GarbageCollectorMaxInterval)
		}
	}

	if !cfg.Http.Enabled && !cfg.Grpc.Enabled {
		return nil, fmt.Errorf("at least one of http and grpc must be enabled")
	}

	return &cfg, nil
}
