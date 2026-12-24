package storage

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/extendedsqlite/table"
	"github.com/0xB1a60/morodb/internal/vfs"
	"github.com/0xB1a60/morodb/internal/vtracker"
	"github.com/0xB1a60/morodb/pkg/cksumvfs"
)

const (
	maxPreparedKeys = 10

	replayLogFile = "replay.log"

	loadingField = "_loading"
)

type Storage struct {
	tracker *vtracker.Client

	tracer  trace.Tracer
	metrics *metrics

	db *sql.DB

	keyVersionedStmt   *sql.Stmt
	writeTimestampStmt *sql.Stmt

	// indexed by the number of keys, index 0 is unused
	statements         [maxPreparedKeys + 1]*sql.Stmt
	keysOnlyStatements [maxPreparedKeys + 1]*sql.Stmt

	writeMu sync.Mutex

	stopCh chan struct{}
	done   chan struct{}
}

func New(ctx context.Context, metricProvider metric.MeterProvider, vfsClient vfs.Client, tracker *vtracker.Client, maintenanceInterval time.Duration) (*Storage, error) {
	m, err := newMetrics(metricProvider)
	if err != nil {
		log.Panicf("BUG: creating metrics: %v", err)
	}

	filePath := vfsClient.Resolve(replayLogFile)

	// opened with the plain driver: checksum_verification=OFF of the replay log driver
	// would make cksumvfs.Enable see the checksums as not enabled
	createDb := func() (*sql.DB, error) {
		db, createErr := sql.Open("sqlite3", extendedsqlite.ConnectionParameters(filePath).
			Replay().
			IncrementalAutoVacuum().
			Build())
		if createErr != nil {
			return nil, fmt.Errorf("opening replay log %s: %w", filePath, createErr)
		}

		if createErr = cksumvfs.Enable(ctx, db); createErr != nil {
			return nil, errors.Join(fmt.Errorf("enabling cksum vfs: %w", createErr), db.Close())
		}
		return db, nil
	}

	db, err := createDb()
	if err != nil {
		return nil, err
	}

	if err = ensureIntegrity(ctx, db); err != nil {
		slog.WarnContext(ctx, "replay log is corrupted, restarting",
			"err", err)

		if err = db.Close(); err != nil {
			slog.ErrorContext(ctx, "err closing database",
				"err", err)
		}

		if err = cleanCorruptedFiles(vfsClient); err != nil {
			return nil, fmt.Errorf("cleaning corrupted files: %w", err)
		}

		db, err = createDb()
		if err != nil {
			return nil, err
		}
	}

	// reopened with the replay log driver, so every pooled connection gets the replay log pragmas,
	// this also reopens the connections after cksumvfs.Enable, as it requires for WAL databases
	if err = db.Close(); err != nil {
		return nil, fmt.Errorf("closing replay log %s: %w", filePath, err)
	}

	db, err = sql.Open(extendedsqlite.ReplayLogDriver, extendedsqlite.ConnectionParameters(filePath).
		Replay().
		Build())
	if err != nil {
		return nil, fmt.Errorf("opening replay log %s: %w", filePath, err)
	}

	// nice buffer for when burst reads come
	db.SetMaxIdleConns(20)

	if _, err = db.ExecContext(ctx, strings.Join([]string{table.Metadata, table.Blocks, table.KVs, table.WriteTimestamps}, "; ")); err != nil {
		return nil, errors.Join(fmt.Errorf("executing query while opening block: %w", err), db.Close())
	}

	keyVersionedStmt, writeTimestampStmt, statements, keysOnlyStatements, err := createPreparedStatements(ctx, db)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("preparing statements: %w", err), db.Close())
	}

	store := &Storage{
		tracker:            tracker,
		tracer:             otel.Tracer("changelog"),
		metrics:            m,
		db:                 db,
		keyVersionedStmt:   keyVersionedStmt,
		writeTimestampStmt: writeTimestampStmt,
		statements:         statements,
		keysOnlyStatements: keysOnlyStatements,
		stopCh:             make(chan struct{}),
		done:               make(chan struct{}),
	}
	go store.schedulePeriodicMaintenance(maintenanceInterval)

	return store, nil
}

type LoadedState struct {
	// field -> value of the database metadata
	Metadata map[string]string

	// the latest write timestamps, version -> time
	WriteTimestamps map[uint64]time.Time

	Blocks []BlockFile
}

func (s *Storage) Load(ctx context.Context) (LoadedState, error) {
	s.metrics.markRead(ctx)

	rows, err := s.db.QueryContext(ctx, `SELECT field, value FROM metadata`)
	if err != nil {
		return LoadedState{}, fmt.Errorf("querying metadata: %w", err)
	}

	values := make(map[string]string)
	for rows.Next() {
		var field string
		var value string

		if err = rows.Scan(&field, &value); err != nil {
			return LoadedState{}, errors.Join(fmt.Errorf("scanning metadata: %w", err), rows.Close())
		}
		values[field] = value
	}

	if err = rows.Err(); err != nil {
		return LoadedState{}, fmt.Errorf("iterating metadata: %w", err)
	}

	if err = rows.Close(); err != nil {
		return LoadedState{}, fmt.Errorf("closing rows: %w", err)
	}

	rows, err = s.db.QueryContext(ctx, `SELECT version, value FROM write_timestamps ORDER BY version DESC LIMIT 1000`)
	if err != nil {
		return LoadedState{}, fmt.Errorf("querying write_timestamps: %w", err)
	}

	writeTimestamps := make(map[uint64]time.Time, 1_000)
	for rows.Next() {
		var version uint64
		var value int64

		if err = rows.Scan(&version, &value); err != nil {
			return LoadedState{}, errors.Join(fmt.Errorf("scanning write_timestamps: %w", err), rows.Close())
		}
		writeTimestamps[version] = time.Unix(value, 0).UTC()
	}

	if err = rows.Err(); err != nil {
		return LoadedState{}, fmt.Errorf("iterating write_timestamps: %w", err)
	}

	if err = rows.Close(); err != nil {
		return LoadedState{}, fmt.Errorf("closing rows: %w", err)
	}

	blocks, err := s.GetBlockFiles(ctx)
	if err != nil {
		return LoadedState{}, fmt.Errorf("loading block files: %w", err)
	}

	return LoadedState{
		Metadata:        values,
		WriteTimestamps: writeTimestamps,
		Blocks:          blocks,
	}, nil
}

func (s *Storage) DB() *sql.DB {
	return s.db
}

// Copy writes a consistent copy of the replay log to filePath. It only reads, so the writers are not blocked.
// The copy has no checksums (reserve=0)
func (s *Storage) Copy(ctx context.Context, filePath string) error {
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", extendedsqlite.FileURI(filePath)+"?reserve=0"); err != nil {
		return fmt.Errorf("copying replay log to %s: %w", filePath, err)
	}
	return nil
}

func (s *Storage) Close() error {
	close(s.stopCh)
	<-s.done

	if err := s.db.Close(); err != nil {
		return fmt.Errorf("closing database: %w", err)
	}
	return nil
}

func (s *Storage) MarkRead() {
	s.metrics.markRead(context.Background())
}

func (s *Storage) MarkLoading(ctx context.Context) error {
	return s.execLocked(ctx, "UPDATE metadata SET value = true WHERE field = ?", loadingField)
}

func (s *Storage) MarkLoadedWithVersion(ctx context.Context, version uint64) error {
	return s.execLocked(ctx, "UPDATE metadata SET value = false, version = ? WHERE field = ?", version, loadingField)
}

func (s *Storage) MarkLoaded(ctx context.Context) error {
	return s.execLocked(ctx, "UPDATE metadata SET value = false WHERE field = ?", loadingField)
}

func ensureIntegrity(ctx context.Context, db *sql.DB) error {
	var result string
	err := db.QueryRowContext(ctx, "PRAGMA integrity_check(1);").Scan(&result)
	if err != nil {
		return fmt.Errorf("checking integrity: %w", err)
	}
	if result != extendedsqlite.IntegrityCheckOk {
		return fmt.Errorf("checking integrity: expected 'ok', got '%s'", result)
	}

	// a new replay log has no metadata table yet, so there is no load to check
	var hasMetadata bool
	err = db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'metadata');").Scan(&hasMetadata)
	if err != nil {
		return fmt.Errorf("checking metadata table: %w", err)
	}
	if !hasMetadata {
		return nil
	}

	var loading bool
	var loadingVersion uint64
	err = db.QueryRowContext(ctx, "SELECT value, version FROM metadata WHERE field = ?;", loadingField).Scan(&loading, &loadingVersion)
	if err != nil {
		return fmt.Errorf("checking loading: %w", err)
	}

	if loading {
		return fmt.Errorf("a previous load was interrupted")
	}

	var loadedVersion uint64
	err = db.QueryRowContext(ctx, "SELECT version FROM metadata WHERE field = 'version';").Scan(&loadedVersion)
	if err != nil {
		return fmt.Errorf("checking loading: %w", err)
	}

	if loadingVersion != loadedVersion {
		return fmt.Errorf("checking loading: expected version %d, got %d", loadedVersion, loadingVersion)
	}
	return nil
}

func cleanCorruptedFiles(vfsClient vfs.Client) error {
	errs := make([]error, 0)
	// the database file with its WAL and shared memory files
	for _, file := range []string{replayLogFile, replayLogFile + "-wal", replayLogFile + "-shm"} {
		if err := vfsClient.Remove(file); err != nil {
			errs = append(errs, fmt.Errorf("removing %s: %w", file, err))
		}
	}
	return errors.Join(errs...)
}

func createPreparedStatements(ctx context.Context, db *sql.DB) (*sql.Stmt, *sql.Stmt, [maxPreparedKeys + 1]*sql.Stmt, [maxPreparedKeys + 1]*sql.Stmt, error) {
	var statements [maxPreparedKeys + 1]*sql.Stmt
	var keysOnlyStatements [maxPreparedKeys + 1]*sql.Stmt

	for i := 1; i <= maxPreparedKeys; i++ {
		q := latestChangesQuery(changeColumns, i)
		statement, err := db.PrepareContext(ctx, q) //nolint:sqlclosecheck // lives as long as the db
		if err != nil {
			return nil, nil, statements, keysOnlyStatements, fmt.Errorf("preparing statement for query (%s): %w", q, err)
		}
		statements[i] = statement

		q = latestChangesQuery(keyChangeColumns, i)
		statement, err = db.PrepareContext(ctx, q) //nolint:sqlclosecheck // lives as long as the db
		if err != nil {
			return nil, nil, statements, keysOnlyStatements, fmt.Errorf("preparing keys only statement for query (%s): %w", q, err)
		}
		keysOnlyStatements[i] = statement
	}

	keyVersionedQuery := `SELECT k.compression, k.value, k.version, k.is_deleted, k.expires_at, k.metadata
FROM kvs k
WHERE k.keyspace = ? AND k.key = ? AND k.version = ?`
	keyVersionedStmt, err := db.PrepareContext(ctx, keyVersionedQuery)
	if err != nil {
		return nil, nil, statements, keysOnlyStatements, fmt.Errorf("preparing statement single versioned for query (%s): %w", keyVersionedQuery, err)
	}

	writeTimestampQuery := "SELECT value FROM write_timestamps WHERE version = ?"
	writeTimestampStmt, err := db.PrepareContext(ctx, writeTimestampQuery)
	if err != nil {
		return nil, nil, statements, keysOnlyStatements, fmt.Errorf("preparing statement write timestamp for query (%s): %w", writeTimestampQuery, err)
	}
	return keyVersionedStmt, writeTimestampStmt, statements, keysOnlyStatements, nil
}
