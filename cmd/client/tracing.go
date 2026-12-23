package main

import (
	"context"
	"fmt"

	"go.opentelemetry.io/contrib/exporters/autoexport"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/sdk/trace"
)

type noopTracingExporter struct{}

func (noopTracingExporter) ExportSpans(context.Context, []trace.ReadOnlySpan) error {
	return nil
}

func (noopTracingExporter) Shutdown(context.Context) error {
	return nil
}

func registerTracingExporter(ctx context.Context, res *resource.Resource) (func(ctx context.Context) error, error) {
	exp, err := autoexport.NewSpanExporter(ctx, autoexport.WithFallbackSpanExporter(func(ctx context.Context) (trace.SpanExporter, error) {
		return noopTracingExporter{}, nil
	}))
	if err != nil {
		return nil, fmt.Errorf("creating tracing exporter: %w", err)
	}

	tracerProvider := trace.NewTracerProvider(
		trace.WithBatcher(exp),
		trace.WithResource(res),
	)
	otel.SetTracerProvider(tracerProvider)

	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	return tracerProvider.Shutdown, nil
}
