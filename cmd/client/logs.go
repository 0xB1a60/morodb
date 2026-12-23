package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/contrib/exporters/autoexport"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
)

type noopLogsExporter struct{}

func (n noopLogsExporter) Export(context.Context, []log.Record) error {
	return nil
}

func (n noopLogsExporter) Shutdown(context.Context) error {
	return nil
}

func (n noopLogsExporter) ForceFlush(context.Context) error {
	return nil
}

func registerLogExporter(ctx context.Context, level slog.Leveler, res *resource.Resource) (func(ctx context.Context) error, error) {
	exp, err := autoexport.NewLogExporter(ctx,
		autoexport.WithFallbackLogExporter(func(context.Context) (log.Exporter, error) {
			return noopLogsExporter{}, nil
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("initializing: %w", err)
	}

	lp := log.NewLoggerProvider(
		log.WithResource(res),
		log.WithProcessor(log.NewBatchProcessor(exp)),
	)
	otel.SetLoggerProvider(lp)

	slog.SetDefault(slog.New(slog.NewMultiHandler(
		slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}),
		otelslog.NewHandler("client", otelslog.WithLoggerProvider(lp)),
	)))
	return lp.Shutdown, nil
}
