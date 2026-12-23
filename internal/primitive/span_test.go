package primitive

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestReportSpan_RecordsErrorAndStatus(t *testing.T) {
	t.Parallel()

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	_, span := tp.Tracer("test").Start(context.Background(), "op")
	cause := fmt.Errorf("something failed")

	got := ReportSpan(span, cause)
	span.End()

	require.Same(t, cause, got)

	ended := recorder.Ended()
	require.Len(t, ended, 1)
	require.Equal(t, codes.Error, ended[0].Status().Code)
	require.Equal(t, "something failed", ended[0].Status().Description)

	events := ended[0].Events()
	require.Len(t, events, 1)
	require.Equal(t, "exception", events[0].Name)
}

func TestReportSpan_ReturnsWrappedErrorUnchanged(t *testing.T) {
	t.Parallel()

	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	_, span := tp.Tracer("test").Start(context.Background(), "op")
	defer span.End()

	sentinel := fmt.Errorf("sentinel")
	wrapped := errors.Join(fmt.Errorf("outer"), sentinel)

	got := ReportSpan(span, wrapped)

	require.ErrorIs(t, got, sentinel)
	require.Equal(t, wrapped, got)
}
