package writeblock

import (
	"context"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/goleak"
)

func TestLoad_CancelledDoesNotLeakDatabase(t *testing.T) {
	existing := goleak.IgnoreCurrent()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := Load(ctx, noop.NewTracerProvider().Tracer(""), filepath.Join(t.TempDir(), "name.block"), nil)
	require.ErrorIs(t, err, context.Canceled)
	goleak.VerifyNone(t, existing)
}
