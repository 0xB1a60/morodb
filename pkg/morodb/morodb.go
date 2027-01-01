package morodb

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/avast/retry-go/v5"
	"github.com/google/uuid"
	"github.com/sourcegraph/conc/pool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/changewatcher"
	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/maintenance"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/periodicsync"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/internal/snapshotfreezer"
	"github.com/0xB1a60/morodb/internal/vfs"
	"github.com/0xB1a60/morodb/internal/vtracker"
	"github.com/0xB1a60/morodb/pkg/batcher"
	_ "github.com/0xB1a60/morodb/pkg/cksumvfs"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

var ErrClosed = fmt.Errorf("closed")

type Database interface {
	ListKeyspaces(ctx context.Context, opts ...ListKeyspacesOption) ([]Keyspace, error)

	ExistKVs(ctx context.Context, keys []types.KVGet, opts ...ExistOption) ([]types.KeyVersioned, error)
	GetKVs(ctx context.Context, keys []types.KVGet, opts ...GetOption) ([]types.KV, error)
	ListKVs(ctx context.Context, keyspace string, opts ...ListKVOption) iter.Seq2[*types.KV, error]
	WatchKVs(ctx context.Context, gf types.WatchFilter, opts ...WatchOption) (<-chan types.WatchResult, error)
	SetKVs(ctx context.Context, values []types.KVSet, opts ...SetOption) (*SetResult, error)
	PatchKVs(ctx context.Context, patches []types.KVPatch) (*PatchResult, error)
	TransactKVs(ctx context.Context, checks []types.KVCheck, writes []types.KVWrite, patches []types.KVPatchWrite, opts ...TransactOption) (*TransactResult, error)
	ExplainFilterKVs(ctx context.Context, filter jqf.Filter, keys []types.KVGet, opts ...ExplainFilterOption) ([]types.TracedKV, error)

	NewSnapshot(ctx context.Context) (*types.SnapshotRead, error)
	FreezeSnapshot(ctx context.Context, s types.SnapshotRead) error
	RemoveSnapshotFreeze(ctx context.Context, s types.SnapshotRead) error

	GetSettings(ctx context.Context) (*GetSettingsResult, error)
	SetSettings(ctx context.Context, opts ...SettingsChangeOption) (*SetSettingsResult, error)

	Close(ctx context.Context) error
}

type DatabaseImpl struct {
	objectStorageClient objectstorage.Client

	vtrackerClient        *vtracker.Client
	changelogClient       *changelog.Client
	blockClient           *block.Client
	lockerClient          *locker.Client
	snapshotFreezerClient *snapshotfreezer.Client
	changeWatcherClient   *changewatcher.Client
	maintenanceClient     *maintenance.Client

	periodicSyncer *periodicsync.Client
	// nil when the maintenance is disabled
	maintenanceScheduler *maintenance.Scheduler

	// telemetry
	tracer trace.Tracer

	// set
	setBatcher   *batcher.Batcher[types.KVSet, *SetResult, setBatchState]
	setRetryOpts []retry.Option

	inflightCounter atomic.Int64
	closed          atomic.Bool
}

func init() {
	uuid.EnableRandPool()
}

func Open(ctx context.Context, objectStorageCfg ObjectStorageConfig, opts ...OpenOption) (Database, error) {
	cfg := primitive.OptsToCfg[OpenConfig](opts...)

	if err := cfg.ApplyDefaults(); err != nil {
		return nil, fmt.Errorf("applying defaults: %w", err)
	}

	if !cfg.customSkipConfigValidation {
		if err := cfg.Validate(); err != nil {
			return nil, fmt.Errorf("validating config: %w", err)
		}
	}

	slog.DebugContext(ctx, "data dir",
		"dir", *cfg.DataDirectory)
	slog.DebugContext(ctx, "set retry config",
		"attempts", cfg.SetRetry.Attempts,
		"delay", cfg.SetRetry.Delay,
		"max delay", cfg.SetRetry.MaxDelay)
	slog.DebugContext(ctx, "set batch config",
		"interval", cfg.SetBatch.Interval,
		"max size", cfg.SetBatch.MaxSize)
	slog.DebugContext(ctx, "watcher config",
		"pull interval", cfg.Watcher.PullInterval,
		"send timeout", cfg.Watcher.SendTimeout,
		"idle snapshot interval", cfg.Watcher.IdleSnapshotInterval)
	slog.DebugContext(ctx, "snapshot freeze config",
		"expire duration", cfg.SnapshotFreeze.ExpireDuration)
	slog.DebugContext(ctx, "periodic syncer config",
		"enabled", cfg.PeriodicSyncer.Enabled,
		"interval", cfg.PeriodicSyncer.Interval)
	slog.DebugContext(ctx, "maintenance config",
		"enabled", cfg.Maintenance.Enabled,
		"min size", cfg.Maintenance.MinSize,
		"block size", cfg.Maintenance.BlockSize,
		"compaction interval", cfg.Maintenance.CompactionInterval,
		"garbage collection interval", cfg.Maintenance.GarbageCollectionInterval)
	slog.DebugContext(ctx, "local storage config",
		"block open allowed", cfg.LocalStorage.BlockOpenAllowed,
		"replay maintenance interval", cfg.LocalStorage.ReplayUpkeepInterval)

	metricProvider := otel.GetMeterProvider()
	if cfg.customMetricProvider != nil {
		metricProvider = cfg.customMetricProvider
	}

	var objectStorageClient objectstorage.Client
	if cfg.customObjectStorageClient != nil {
		objectStorageClient = cfg.customObjectStorageClient
	} else {
		client, err := objectstorage.New(ctx, metricProvider, objectstorage.Options{
			Type:            objectStorageCfg.Type,
			Endpoint:        objectStorageCfg.Endpoint,
			Region:          objectStorageCfg.Region,
			AccessKeyId:     objectStorageCfg.AccessKeyId,
			SecretAccessKey: objectStorageCfg.SecretAccessKey,
			BucketName:      objectStorageCfg.BucketName,
			UsePathStyle:    objectStorageCfg.UsePathStyle,
		})
		if err != nil {
			return nil, fmt.Errorf("creating object storage client: %w", err)
		}
		objectStorageClient = client
	}

	// create the bucket if it does not exist
	if err := objectStorageClient.CreateBucket(ctx); err != nil {
		return nil, err
	}

	minioFamilyGapListMitigation := objectStorageClient.Server().IsMinioFamily
	if cfg.Mitigation.MinioFamilyGapList != nil {
		minioFamilyGapListMitigation = *cfg.Mitigation.MinioFamilyGapList
	}

	if minioFamilyGapListMitigation {
		slog.WarnContext(ctx,
			"detected minio-family object storage, applying gap list mitigation, see https://github.com/pgsty/silo/issues/463 for more info")
	}

	vfsClient, err := vfs.New(*cfg.DataDirectory)
	if err != nil {
		return nil, fmt.Errorf("initializing vfs: %w", err)
	}

	vtrackerClient := vtracker.New()

	changelogCfg := changelog.Config{
		MaintenanceInterval:          cfg.LocalStorage.ReplayUpkeepInterval,
		MinioFamilyGapListMitigation: minioFamilyGapListMitigation,
	}
	changelogClient, err := changelog.New(ctx, metricProvider, vfsClient, objectStorageClient, vtrackerClient, changelogCfg)
	if err != nil {
		return nil, fmt.Errorf("initializing changelog client: %w", err)
	}

	sm, err := changelogClient.Sync()
	if err != nil {
		return nil, fmt.Errorf("syncing changelog: %w", err)
	}

	blockClient, err := block.New(vfsClient, objectStorageClient, metricProvider, cfg.LocalStorage.BlockOpenAllowed, sm)
	if err != nil {
		return nil, fmt.Errorf("creating block client: %w", err)
	}

	if err = blockClient.Sync(ctx, sm); err != nil {
		return nil, fmt.Errorf("loading blocks: %w", err)
	}

	slog.DebugContext(ctx, "database state",
		"version", sm.Version,
		"low_version", sm.LowVersion,
		"block_version", sm.BlockVersion,
		"block_count", len(sm.Blocks),
		"block_index", sm.Settings.BlockIndex,
		"compression", sm.Settings.Compression)

	setRetryOpts := buildRetryOpts(*cfg.SetRetry)

	lockerClient := locker.New(metricProvider, objectStorageClient, setRetryOpts)

	maintenanceClient := maintenance.New(metricProvider, vfsClient, blockClient, objectStorageClient, changelogClient, lockerClient)
	snapshotFreezerClient := snapshotfreezer.New(lockerClient, cfg.SnapshotFreeze.ExpireDuration)

	var periodicSyncer *periodicsync.Client
	if cfg.PeriodicSyncer.Enabled {
		periodicSyncer = periodicsync.New(cfg.PeriodicSyncer.Interval, changelogClient, blockClient)
	}

	changeWatcherClient := changewatcher.New(objectStorageClient, changelogClient, lockerClient, vtrackerClient,
		periodicSyncer, cfg.Watcher.PullInterval, cfg.Watcher.SendTimeout, cfg.Watcher.IdleSnapshotInterval)

	var maintenanceScheduler *maintenance.Scheduler
	if cfg.Maintenance.Enabled {
		maintenanceScheduler = maintenance.NewScheduler(maintenanceClient, lockerClient, maintenance.SchedulerConfig{
			Compaction: maintenance.CompactionConfig{
				MinSize:   cfg.Maintenance.MinSize,
				BlockSize: cfg.Maintenance.BlockSize,
			},
			CompactionInterval:        cfg.Maintenance.CompactionInterval,
			GarbageCollectionInterval: cfg.Maintenance.GarbageCollectionInterval,
		})
	}

	return &DatabaseImpl{
		objectStorageClient: objectStorageClient,

		vtrackerClient:        vtrackerClient,
		changelogClient:       changelogClient,
		blockClient:           blockClient,
		lockerClient:          lockerClient,
		snapshotFreezerClient: snapshotFreezerClient,
		changeWatcherClient:   changeWatcherClient,
		maintenanceClient:     maintenanceClient,

		periodicSyncer:       periodicSyncer,
		maintenanceScheduler: maintenanceScheduler,

		tracer: otel.Tracer("base"),

		setBatcher: buildSetBatcher(changelogClient, cfg.SetBatch, setRetryOpts),
		// the options do not change after start, so cache them to reduce objects created
		setRetryOpts: setRetryOpts,
	}, nil
}

func (d *DatabaseImpl) isClosed() bool {
	if d.periodicSyncer != nil {
		d.periodicSyncer.SkipNextSync()
	}
	return d.closed.Load()
}

func (d *DatabaseImpl) Close(ctx context.Context) error {
	if d.closed.Swap(true) {
		return userErr(ErrClosed)
	}

	batchErr := d.setBatcher.Shutdown(ctx)

	for {
		if d.inflightCounter.Load() != 0 {
			if err := ctx.Err(); err != nil {
				return errors.Join(err, batchErr, d.release(ctx))
			}
			time.Sleep(time.Millisecond)
			continue
		}
		break
	}

	return errors.Join(d.release(ctx), batchErr)
}

func (d *DatabaseImpl) release(ctx context.Context) error {
	// the clients whose goroutines call into the others stop first, so none of them runs against a closed client
	users := pool.New()
	users.Go(d.changeWatcherClient.Close)
	users.Go(d.snapshotFreezerClient.Close)
	if d.periodicSyncer != nil {
		users.Go(d.periodicSyncer.Close)
	}
	if d.maintenanceScheduler != nil {
		users.Go(d.maintenanceScheduler.Close)
	}
	users.Wait()

	p := pool.New().WithErrors()
	p.Go(d.changelogClient.Close)
	p.Go(func() error {
		d.blockClient.Close()
		return nil
	})
	p.Go(func() error {
		return d.lockerClient.Close(ctx)
	})
	p.Go(func() error {
		d.vtrackerClient.Close()
		return nil
	})
	return p.Wait()
}
