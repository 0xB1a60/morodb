package storage

import (
	"bytes"
	"database/sql"
	"log"
	"log/slog"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/0xB1a60/morodb/internal/vfs/localfs"
	"github.com/0xB1a60/morodb/internal/vtracker"
)

func newMaintenanceStorage(t *testing.T) *Storage {
	t.Helper()

	fs, err := localfs.New(t.TempDir())
	require.NoError(t, err)

	tracker := vtracker.New()
	t.Cleanup(tracker.Close)

	s, err := New(t.Context(), noop.NewMeterProvider(), fs, tracker, time.Hour)
	require.NoError(t, err)
	return s
}

// not parallel, the default logger is replaced
func TestClose_DuringPeriodicMaintenance(t *testing.T) {
	tests := []struct {
		name string
		// makes a query of the maintenance call running() until it is interrupted
		setup string
	}{
		{
			name: "integrity check",
			setup: `PRAGMA ignore_check_constraints = ON;
				CREATE TABLE slow (id INTEGER PRIMARY KEY, CHECK (running()));
				WITH RECURSIVE ids(id) AS (SELECT 1 UNION ALL SELECT id + 1 FROM ids WHERE id < 100000)
				INSERT INTO slow SELECT id FROM ids;
				PRAGMA ignore_check_constraints = OFF;`,
		},
		{
			name: "lowest available version",
			setup: `DROP TABLE metadata;
				CREATE VIEW metadata AS
				WITH RECURSIVE ids(id) AS (SELECT 1 UNION ALL SELECT id + 1 FROM ids)
				SELECT 'low_version' AS field, id AS value FROM ids WHERE NOT running();`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			started := make(chan struct{}, 1)

			// a driver can not be registered twice, the path is unique also with -count
			filePath := t.TempDir() + "/replay.log"
			driverName := "sqlite3_" + filePath
			sql.Register(driverName, &sqlite3.SQLiteDriver{
				ConnectHook: func(conn *sqlite3.SQLiteConn) error {
					return conn.RegisterFunc("running", func() bool {
						select {
						case started <- struct{}{}:
						default:
						}
						time.Sleep(time.Millisecond)
						return true
					}, true)
				},
			})

			base := newMaintenanceStorage(t)
			require.NoError(t, base.Close())

			db, err := sql.Open(driverName, "file:"+filePath)
			require.NoError(t, err)

			_, err = db.ExecContext(t.Context(), "CREATE TABLE metadata (field TEXT PRIMARY KEY, value TEXT)")
			require.NoError(t, err)
			_, err = db.ExecContext(t.Context(), test.setup)
			require.NoError(t, err)
			require.Empty(t, started, "the setup must not call running()")

			s := &Storage{
				tracker: base.tracker,
				tracer:  base.tracer,
				metrics: base.metrics,
				db:      db,
				stopCh:  make(chan struct{}),
				done:    make(chan struct{}),
			}

			var logs bytes.Buffer
			captureLogs(t, &logs)

			finished := make(chan struct{})
			go func() {
				defer close(finished)
				assert.NotPanics(t, func() {
					s.schedulePeriodicMaintenance(time.Millisecond)
				})
			}()

			select {
			case <-started:
			case <-time.After(30 * time.Second):
				require.Fail(t, "the query did not start")
			}

			require.NoError(t, s.Close())
			<-finished
			require.Empty(t, logs.String())
		})
	}
}

func captureLogs(t *testing.T, logs *bytes.Buffer) {
	t.Helper()

	// slog.SetDefault also redirects the log package, which it does not undo
	logger, writer, flags := slog.Default(), log.Writer(), log.Flags()
	t.Cleanup(func() {
		slog.SetDefault(logger)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
}

func TestRunPeriodicMaintenance_PanicsOnOtherErrors(t *testing.T) {
	t.Parallel()

	t.Run("integrity check fails to run", func(t *testing.T) {
		t.Parallel()

		s := newMaintenanceStorage(t)
		require.NoError(t, s.db.Close())

		require.PanicsWithValue(t, "BUG: database is corrupted: sql: database is closed", func() {
			_ = s.runPeriodicMaintenance()
		})
		require.NoError(t, s.Close())
	})

	t.Run("integrity check finds a problem", func(t *testing.T) {
		t.Parallel()

		s := newMaintenanceStorage(t)
		_, err := s.db.ExecContext(t.Context(), `PRAGMA ignore_check_constraints = ON;
			CREATE TABLE invalid (id INTEGER PRIMARY KEY, CHECK (id > 1));
			INSERT INTO invalid VALUES (1);
			PRAGMA ignore_check_constraints = OFF;`)
		require.NoError(t, err)

		require.PanicsWithValue(t, "BUG: database failed integrity_check: CHECK constraint failed in invalid", func() {
			_ = s.runPeriodicMaintenance()
		})
		require.NoError(t, s.Close())
	})

	t.Run("lowest available version", func(t *testing.T) {
		t.Parallel()

		s := newMaintenanceStorage(t)
		_, err := s.db.ExecContext(t.Context(), "DROP TABLE metadata")
		require.NoError(t, err)

		require.PanicsWithValue(t, "BUG: scanning lowest available version: no such table: metadata", func() {
			_ = s.runPeriodicMaintenance()
		})
		require.NoError(t, s.Close())
	})
}
