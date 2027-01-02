package writeblock

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestVectorsFollowTheirKey(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	load := func(name string) *Block {
		wb, err := Load(t.Context(), noop.NewTracerProvider().Tracer(""), filepath.Join(dir, name), nil)
		require.NoError(t, err)
		t.Cleanup(func() { wb.CloseDB(t.Context()) })
		return wb
	}
	vectors := func(wb *Block) []string {
		rows, err := wb.db.QueryContext(t.Context(), "SELECT key || ' ' || path || ' ' || hex(vector) FROM vectors ORDER BY key, path")
		require.NoError(t, err)
		defer func() { require.NoError(t, rows.Close()) }()

		var got []string
		for rows.Next() {
			var row string
			require.NoError(t, rows.Scan(&row))
			got = append(got, row)
		}
		require.NoError(t, rows.Err())
		return got
	}

	from, to := load("1.block"), load("2.block")
	_, err := from.db.ExecContext(t.Context(), `
INSERT INTO kvs (key, value, version, expires_at) VALUES ('a', '{}', 1, NULL), ('b', '{}', 1, '100'), ('c', '{}', 1, NULL);
INSERT INTO vectors (path, key, vector) VALUES ('v', 'a', x'01'), ('v', 'b', x'02'), ('w', 'b', x'03'), ('v', 'c', x'04'), ('w', 'c', x'05');`)
	require.NoError(t, err)

	require.NoError(t, from.RemoveExpired(t.Context(), time.Unix(200, 0)))
	require.Equal(t, []string{"a v 01", "c v 04", "c w 05"}, vectors(from))

	distributor := load("distributor.db")
	_, err = distributor.db.ExecContext(t.Context(), `
CREATE TABLE future_distribution (key TEXT, old_location INT, new_location INT);
INSERT INTO future_distribution VALUES ('a', 1, 1), ('c', 1, 2);`)
	require.NoError(t, err)

	require.NoError(t, to.MoveFrom(t.Context(), distributor.Path(), from, 1, 2))
	require.Equal(t, []string{"a v 01"}, vectors(from))
	require.Equal(t, []string{"c v 04", "c w 05"}, vectors(to))
}
