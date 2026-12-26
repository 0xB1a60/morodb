package writeblock

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/goleak"

	"github.com/0xB1a60/morodb/internal/compression"
)

func TestLoad_CancelledDoesNotLeakDatabase(t *testing.T) {
	existing := goleak.IgnoreCurrent()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := Load(ctx, noop.NewTracerProvider().Tracer(""), filepath.Join(t.TempDir(), "name.block"), nil)
	require.ErrorIs(t, err, context.Canceled)
	goleak.VerifyNone(t, existing)
}

func TestSetCompression(t *testing.T) {
	t.Parallel()

	wb, err := Load(t.Context(), noop.NewTracerProvider().Tracer(""), filepath.Join(t.TempDir(), "name.block"), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = wb.db.Close() })

	small := `{"k":"v"}`
	big := `{"k":"` + strings.Repeat("a", 2_000) + `"}`
	for key, value := range map[string]string{"a": small, "b": big, "c": small, "d": big} {
		_, err = wb.db.ExecContext(t.Context(), "INSERT INTO kvs (key, value, version) VALUES (?, ?, 1)", key, []byte(value))
		require.NoError(t, err)
	}

	// repeated, as the values can already be in the wanted form
	for _, enabled := range []bool{true, true, false, false, true} {
		require.NoError(t, wb.SetCompression(t.Context(), enabled))

		for key, want := range map[string]string{"a": small, "b": big, "c": small, "d": big} {
			var stored []byte
			require.NoError(t, wb.db.QueryRowContext(t.Context(), "SELECT value FROM kvs WHERE key = ?", key).Scan(&stored))
			require.Equal(t, enabled && want == big, compression.IsCompressed(stored), key)

			if compression.IsCompressed(stored) {
				value, err := compression.Decompress(stored)
				require.NoError(t, err)
				stored = value.B
			}
			require.Equal(t, want, string(stored))
		}
	}
}
