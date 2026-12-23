package objectstorage

import (
	"context"
	"io"
	"iter"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/0xB1a60/morodb/internal/primitive"
)

type tracerClientWrapper struct {
	client Client

	tracer trace.Tracer

	opts Options
}

func (tc *tracerClientWrapper) ServerTime() time.Time {
	return tc.client.ServerTime()
}

func (tc *tracerClientWrapper) Server() ServerInfo {
	return tc.client.Server()
}

func (tc *tracerClientWrapper) CreateBucket(ctx context.Context) error {
	ctx, span := tc.tracer.Start(ctx, "CreateBucket",
		trace.WithAttributes(attribute.String("name", tc.opts.BucketName)))
	defer span.End()

	err := tc.client.CreateBucket(ctx)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return err
}

func (tc *tracerClientWrapper) ListObjects(ctx context.Context, opts ListObjectsOptions) iter.Seq2[*ObjectInfo, error] {
	start := time.Now()
	ctx, span := tc.tracer.Start(ctx, "ListObjects", trace.WithTimestamp(start))

	// Measuring the time taken by a seq is not straightforward,
	// because the iterator invokes a callback
	// To get accurate timing, we need to pause the timer while the callback runs
	timer := pausableTimer{}
	timer.Start()

	iterSeq := tc.client.ListObjects(ctx, opts)

	objectCounter := 0

	setAttributesFunc := func() {
		timer.Pause()
		span.SetAttributes(attribute.Int("objectCount", objectCounter))
		span.End(trace.WithTimestamp(start.Add(timer.Elapsed())))
	}

	return func(yield func(*ObjectInfo, error) bool) {
		for objectInfo, err := range iterSeq {
			objectCounter++
			if err != nil {
				_ = primitive.ReportSpan(span, err)
				setAttributesFunc()
			}

			timer.Pause()
			continueExecution := yield(objectInfo, err)
			timer.Resume()

			if !continueExecution {
				setAttributesFunc()
				return
			}

			if err != nil {
				return
			}
		}
		setAttributesFunc()
	}
}

func (tc *tracerClientWrapper) StatObject(ctx context.Context, objectName string) (*DetailedObjectInfo, error) {
	ctx, span := tc.tracer.Start(ctx, "StatObject",
		trace.WithAttributes(attribute.String("name", objectName)))
	defer span.End()

	objectInfo, err := tc.client.StatObject(ctx, objectName)
	if err != nil {
		_ = primitive.ReportSpan(span, err)
	}
	return objectInfo, err
}

func (tc *tracerClientWrapper) GetObject(ctx context.Context, objectName string) (*ObjectWithBody, error) {
	ctx, span := tc.tracer.Start(ctx, "GetObject",
		trace.WithAttributes(attribute.String("name", objectName)))
	defer span.End()

	objectResult, err := tc.client.GetObject(ctx, objectName)
	if err != nil {
		_ = primitive.ReportSpan(span, err)
	}
	return objectResult, err
}

func (tc *tracerClientWrapper) PutObject(ctx context.Context, objectName string, reader io.ReadSeeker, size uint64, opts PutObjectOptions) error {
	ctx, span := tc.tracer.Start(ctx, "PutObject",
		trace.WithAttributes(attribute.String("name", objectName)))
	defer span.End()

	err := tc.client.PutObject(ctx, objectName, reader, size, opts)
	if err != nil {
		_ = primitive.ReportSpan(span, err)
	}
	return err
}

func (tc *tracerClientWrapper) RemoveObjects(ctx context.Context, objectNames []string) error {
	ctx, span := tc.tracer.Start(ctx, "RemoveObjects",
		trace.WithAttributes(attribute.StringSlice("names", objectNames)))
	defer span.End()

	err := tc.client.RemoveObjects(ctx, objectNames)
	if err != nil {
		_ = primitive.ReportSpan(span, err)
	}
	return err
}

func addTracer(client Client, opts Options) *tracerClientWrapper {
	return &tracerClientWrapper{
		client: client,
		tracer: otel.Tracer("object-storage", trace.WithInstrumentationAttributes(
			attribute.String("bucket", opts.BucketName),
		)),
		opts: opts,
	}
}

// pausableTimer is a timer that can be started, paused, and resumed
// It tracks elapsed time while allowing periods of suspension
type pausableTimer struct {
	start    time.Time
	elapsed  time.Duration
	pausedAt time.Time
	paused   bool
}

func (t *pausableTimer) Start() {
	t.start = time.Now()
}

func (t *pausableTimer) Pause() {
	if t.paused {
		return
	}
	t.pausedAt = time.Now()
	t.paused = true
}

func (t *pausableTimer) Resume() {
	if !t.paused {
		return
	}
	t.elapsed += time.Since(t.pausedAt)
	t.paused = false
}

func (t *pausableTimer) Elapsed() time.Duration {
	if t.paused {
		return time.Since(t.start) - t.elapsed - time.Since(t.pausedAt)
	}
	return time.Since(t.start) - t.elapsed
}
