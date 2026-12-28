package main

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/semconv/v1.43.0"
	"golang.org/x/sync/errgroup"

	"github.com/0xB1a60/morodb/cmd/client/grpc"
	"github.com/0xB1a60/morodb/cmd/client/http"
	"github.com/0xB1a60/morodb/pkg/morodb"
)

// injected during build
var appVersion = "main"

func main() {
	// set default
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	})))

	cfg, err := loadConfig()
	if err != nil {
		log.Panicf("failed to load config: %v", err)
	}

	ctx, cancelFunc := signal.NotifyContext(context.Background(),
		syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer cancelFunc()

	serviceVersion := deriveServiceVersion()

	// telemetry
	res, err := resource.New(ctx,
		resource.WithAttributes(
			semconv.ServiceName("client"),
			semconv.ServiceVersion(serviceVersion),
		),
		resource.WithFromEnv(),
	)
	if err != nil {
		log.Panicf("failed to init telemetry resources: %v", err)
	}

	// tracing
	shutdownTracingExporter, err := registerTracingExporter(ctx, res)
	if err != nil {
		log.Panicf("failed to register tracing exporter: %v", err)
	}

	// metrics
	shutdownMetricsExporter, err := registerMetricsExporter(ctx, res)
	if err != nil {
		log.Panicf("failed to register metrics exporter: %v", err)
	}

	// logs
	shutdownLogExporter, err := registerLogExporter(ctx, cfg.LogLevel, res)
	if err != nil {
		log.Panicf("failed to register log exporter: %v", err)
	}

	openOptions := []morodb.OpenOption{
		morodb.WithDataDirectory(cfg.DataDir),
		morodb.WithSetRetry(morodb.SetRetryConfig{
			Attempts: cfg.SetRetry.Attempts,
			Delay:    cfg.SetRetry.Delay,
			MaxDelay: cfg.SetRetry.MaxDelay,
		}),
		morodb.WithSetBatchConfig(morodb.SetBatchConfig{
			Interval: cfg.SetBatch.Interval,
			MaxSize:  cfg.SetBatch.MaxSize,
		}),
		morodb.WithWatcher(morodb.WatcherConfig{
			PullInterval:         cfg.Watcher.PullInterval,
			SendTimeout:          cfg.Watcher.SendTimeout,
			IdleSnapshotInterval: cfg.Watcher.IdleSnapshotInterval,
		}),
		morodb.WithSnapshotFreeze(morodb.SnapshotFreezeConfig{
			ExpireDuration: cfg.SnapshotFreeze.ExpireDuration,
		}),
		morodb.WithPeriodicSyncer(morodb.PeriodicSyncerConfig{
			Enabled:  cfg.PeriodicSyncer.Enabled,
			Interval: cfg.PeriodicSyncer.Interval,
		}),
		morodb.WithMaintenance(morodb.MaintenanceConfig{
			Enabled:                   cfg.Maintenance.Enabled,
			MinSize:                   cfg.Maintenance.MinSize,
			BlockSize:                 cfg.Maintenance.BlockSize,
			CompactionInterval:        cfg.Maintenance.CompactionInterval,
			GarbageCollectionInterval: cfg.Maintenance.GarbageCollectionInterval,
		}),
		morodb.WithLocalStorage(morodb.LocalStorageConfig{
			BlockOpenAllowed:     cfg.LocalStorage.BlockOpenAllowed,
			ReplayUpkeepInterval: cfg.LocalStorage.ReplayUpkeepInterval,
		}),
		morodb.WithMitigation(morodb.MitigationConfig{
			MinioFamilyGapList: cfg.Mitigation.MinioFamilyGapList,
		}),
	}

	db, err := morodb.Open(ctx, morodb.ObjectStorageConfig{
		Type:            cfg.ObjectStorage.Type,
		Endpoint:        cfg.ObjectStorage.Endpoint,
		Region:          cfg.ObjectStorage.Region,
		AccessKeyId:     cfg.ObjectStorage.AccessKeyId,
		SecretAccessKey: cfg.ObjectStorage.SecretAccessKey,
		BucketName:      cfg.ObjectStorage.BucketName,
		UsePathStyle:    cfg.ObjectStorage.UsePathStyle,
	}, openOptions...)
	if err != nil {
		log.Panicf("failed to init database: %v", err)
	}

	context.AfterFunc(ctx, func() {
		// stops catching the signals, so that the next one ends the process
		cancelFunc()
		slog.InfoContext(ctx, "shutting down gracefully, press Ctrl+C to force")
	})

	// when one of the servers fails, the other is stopped as well
	servers, serversCtx := errgroup.WithContext(ctx)
	if cfg.Http.Enabled {
		servers.Go(func() error {
			if err := http.Serve(serversCtx, http.Config{
				Port:               cfg.Http.Port,
				SwaggerDocsEnabled: cfg.Http.SwaggerDocsEnabled,
				McpEnabled:         cfg.Http.McpEnabled,
				UIEnabled:          cfg.Http.UIEnabled,
				Version:            serviceVersion,
			}, db); err != nil {
				return fmt.Errorf("http: %w", err)
			}
			return nil
		})
	}

	if cfg.Grpc.Enabled {
		servers.Go(func() error {
			if err := grpc.Serve(serversCtx, grpc.Config{
				Port: cfg.Grpc.Port,
			}, db); err != nil {
				return fmt.Errorf("grpc: %w", err)
			}
			return nil
		})
	}

	serveErr := servers.Wait()
	if serveErr != nil {
		slog.Error("failed to serve",
			"err", serveErr)
	}

	// a server can also fail on its own, what still uses the context must stop in that case as well
	cancelFunc()

	const (
		databaseTimeout  = 20 * time.Second
		telemetryTimeout = 10 * time.Second
	)

	waitAtMost(databaseTimeout, func(ctx context.Context) {
		if err := db.Close(ctx); err != nil {
			slog.Error("error shutting down database",
				"err", err)
		}
	})

	// after the database, whose logs, metrics and traces of closing would otherwise be lost
	waitAtMost(telemetryTimeout, func(ctx context.Context) {
		var wg sync.WaitGroup
		wg.Go(func() {
			if err := shutdownTracingExporter(ctx); err != nil {
				slog.Error("error shutting down tracer",
					"err", err)
			}
		})

		wg.Go(func() {
			if err := shutdownMetricsExporter(ctx); err != nil {
				slog.Error("error shutting down metrics",
					"err", err)
			}
		})

		wg.Go(func() {
			if err := shutdownLogExporter(ctx); err != nil {
				slog.Error("error shutting down log exporter",
					"err", err)
			}
		})
		wg.Wait()
	})

	if serveErr != nil {
		os.Exit(1) //nolint:gocritic // cancelFunc is already called above
	}
}

// waitAtMost returns when the function does or when the timeout has passed, as not everything stops with the context
func waitAtMost(timeout time.Duration, fn func(ctx context.Context)) {
	ctx, cancelFunc := context.WithTimeout(context.Background(), timeout)
	defer cancelFunc()

	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(ctx)
	}()

	select {
	case <-ctx.Done():
	case <-done:
	}
}

func deriveServiceVersion() string {
	if appVersion != "main" {
		return appVersion
	}

	info, ok := debug.ReadBuildInfo()
	if !ok {
		return appVersion
	}

	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	return appVersion
}
