package storage

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/goleak"

	"github.com/0xB1a60/morodb/internal/vfs/localfs"
	"github.com/0xB1a60/morodb/internal/vtracker"
)

// The replay log PRAGMAs (wal_autocheckpoint=0, checksum_verification=OFF, mmap_size=0) are connection settings,
// but New runs them once on the pool, so only that one connection gets them: every other pooled connection
// keeps checkpointing automatically and verifying checksums
func TestNewAppliesPragmasToEveryConnection(t *testing.T) {
	t.Parallel()

	fs, err := localfs.New(t.TempDir())
	require.NoError(t, err)

	tracker := vtracker.New()
	defer tracker.Close()

	s, err := New(t.Context(), noop.NewMeterProvider(), fs, tracker, time.Hour)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, s.Close())
	}()

	conns := make([]*sql.Conn, 0, 3)
	for range 3 {
		conn, err := s.db.Conn(t.Context())
		require.NoError(t, err)
		conns = append(conns, conn)
	}

	for i, conn := range conns {
		var autoCheckpoint int
		require.NoError(t, conn.QueryRowContext(t.Context(), "PRAGMA wal_autocheckpoint").Scan(&autoCheckpoint))
		require.Equal(t, 0, autoCheckpoint, "connection %d", i)

		var checksumVerification int
		require.NoError(t, conn.QueryRowContext(t.Context(), "PRAGMA checksum_verification").Scan(&checksumVerification))
		require.Equal(t, 0, checksumVerification, "connection %d", i)
	}

	for _, conn := range conns {
		require.NoError(t, conn.Close())
	}
}

// not parallel, the goroutines of the other tests would be reported as leaked
func TestNew_CancelledDoesNotLeakDatabase(t *testing.T) {
	fs, err := localfs.New(t.TempDir())
	require.NoError(t, err)

	existing := goleak.IgnoreCurrent()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = New(ctx, noop.NewMeterProvider(), fs, nil, time.Hour)
	require.ErrorIs(t, err, context.Canceled)
	goleak.VerifyNone(t, existing)
}
