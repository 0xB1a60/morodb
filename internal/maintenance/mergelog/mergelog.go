package mergelog

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"math"
	"path"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/tidwall/sjson"
	"go.opentelemetry.io/otel/trace"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/compression"
	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/vfs"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
)

//go:embed clean_old_versions.sql
var cleanOldVersionsSQL string

//go:embed verify_empty.sql
var verifyEmptySQL string

//go:embed has_live_key.sql
var hasLiveKeySQL string

const fileName = "merge.log"

// MergeLog holds the changes being compacted into the blocks: a copy of the replay log cut down to the versions being
// compacted, keeping only the latest change per key, with the write timestamps resolved and the expired keys turned
// into deletes. The blocks drain it keyspace by keyspace, once every change is in a block it is empty
type MergeLog struct {
	vfsClient       vfs.Client
	changelogClient *changelog.Client

	tracer trace.Tracer

	// dir is relative to the vfs, path is resolved
	dir       string
	path      string
	keyspaces []string
}

// Build builds the merge log in dir from a copy of the replay log: after the sync it holds every log up to the synced
// version, which is at least the highest version being compacted, so the logs do not have to be downloaded again
func Build(ctx context.Context, tracer trace.Tracer, vfsClient vfs.Client, changelogClient *changelog.Client, dir string,
	currentLogs []changelog.ChangelogObject, expiredBefore time.Time) (*MergeLog, error) {
	ctx, span := tracer.Start(ctx, "MergeLog")
	defer span.End()

	ml := &MergeLog{
		vfsClient:       vfsClient,
		changelogClient: changelogClient,
		tracer:          tracer,
		dir:             dir,
		path:            vfsClient.Resolve(dir, fileName),
	}

	if err := ml.changelogClient.Storage().Copy(ctx, ml.path); err != nil {
		return nil, fmt.Errorf("copying replay log: %w", err)
	}

	db, err := sql.Open("sqlite3", extendedsqlite.ConnectionParameters(ml.path).Build())
	if err != nil {
		return nil, fmt.Errorf("opening merge log %s: %w", ml.path, err)
	}

	if err := ml.build(ctx, db, currentLogs, expiredBefore); err != nil {
		if closeErr := db.Close(); closeErr != nil {
			slog.ErrorContext(ctx, "err closing merge log",
				"err", closeErr)
		}
		return nil, err
	}

	if err := db.Close(); err != nil {
		return nil, fmt.Errorf("closing database connection: %w", err)
	}
	return ml, nil
}

func (ml *MergeLog) build(ctx context.Context, db *sql.DB, currentLogs []changelog.ChangelogObject, expiredBefore time.Time) error {
	pragmas := extendedsqlite.Pragmas().Build()
	if _, err := db.ExecContext(ctx, pragmas); err != nil {
		return fmt.Errorf("applying pragmas(%s): %w", pragmas, err)
	}

	// single writer only
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	// only the kvs are merged
	if _, err := db.ExecContext(ctx, "DROP TABLE metadata; DROP TABLE blocks; DROP TABLE write_timestamps"); err != nil {
		return fmt.Errorf("dropping replay log tables: %w", err)
	}

	if err := ml.keepVersions(ctx, db, currentLogs); err != nil {
		return err
	}

	if _, err := db.ExecContext(ctx, cleanOldVersionsSQL); err != nil {
		return fmt.Errorf("cleaning up log: %w", err)
	}

	if err := ml.resolveWriteTimestamps(ctx, db); err != nil {
		return fmt.Errorf("resolving timestamps: %w", err)
	}

	if err := ml.expire(ctx, db, expiredBefore); err != nil {
		return fmt.Errorf("expiring log: %w", err)
	}

	keyspaces, err := ml.loadKeyspaces(ctx, db)
	if err != nil {
		return err
	}
	ml.keyspaces = keyspaces
	return nil
}

func (ml *MergeLog) Path() string {
	return ml.path
}

func (ml *MergeLog) Keyspaces() []string {
	return ml.keyspaces
}

// HasLiveKeys reports whether the latest change of any key of the keyspace is not a delete
func (ml *MergeLog) HasLiveKeys(ctx context.Context, keyspace string) (bool, error) {
	return ml.exists(ctx, hasLiveKeySQL, keyspace)
}

func (ml *MergeLog) VerifyEmpty(ctx context.Context) error {
	exists, err := ml.exists(ctx, verifyEmptySQL)
	if err != nil {
		return err
	}

	if exists {
		return fmt.Errorf("log is not empty")
	}
	return nil
}

func (ml *MergeLog) Remove() error {
	return ml.vfsClient.Remove(path.Join(ml.dir, fileName))
}

func (ml *MergeLog) exists(ctx context.Context, query string, args ...any) (bool, error) {
	db, err := sql.Open("sqlite3", extendedsqlite.ConnectionParameters(ml.path).ReadOnly().Build())
	if err != nil {
		return false, fmt.Errorf("opening database %s: %w", ml.path, err)
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			// the error is not fatal as we are only reading
			slog.ErrorContext(ctx, "err closing merge log",
				"err", closeErr)
		}
	}()

	row := db.QueryRowContext(ctx, query, args...)

	var exists bool
	if err = row.Scan(&exists); err != nil {
		return false, fmt.Errorf("scanning kv for empty keyspace: %w", err)
	}

	if err = row.Err(); err != nil {
		return false, fmt.Errorf("querying database %s: %w", ml.path, err)
	}
	return exists, nil
}

func (ml *MergeLog) keepVersions(ctx context.Context, db *sql.DB, currentLogs []changelog.ChangelogObject) error {
	if len(currentLogs) == 0 {
		// only a settings change, nothing of the replay log is compacted
		if _, err := db.ExecContext(ctx, "DELETE FROM kvs"); err != nil {
			return fmt.Errorf("removing versions not being compacted: %w", err)
		}
		return nil
	}

	// the versions being compacted have no gaps: the logs are sequential, only the ones up to the last compaction
	// are left out and the compaction logs have no kvs
	var low, high uint64 = math.MaxUint64, 0
	for _, currentLog := range currentLogs {
		low = min(low, currentLog.Version)
		high = max(high, currentLog.Version)
	}

	// the replay log also holds versions which are already compacted or are newer than the ones being compacted
	if _, err := db.ExecContext(ctx, "DELETE FROM kvs WHERE version < ? OR version > ?", low, high); err != nil {
		return fmt.Errorf("removing versions not being compacted: %w", err)
	}
	return nil
}

func (ml *MergeLog) loadKeyspaces(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, "select distinct keyspace FROM kvs")
	if err != nil {
		return nil, fmt.Errorf("querying kv for keyspaces: %w", err)
	}

	var keyspaces []string
	for rows.Next() {
		var keyspace string
		if err := rows.Scan(&keyspace); err != nil {
			return nil, errors.Join(fmt.Errorf("scanning kv for keyspaces: %w", err), rows.Close())
		}
		keyspaces = append(keyspaces, keyspace)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating kv for keyspaces: %w", err)
	}

	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("closing keyspaces rows: %w", err)
	}
	return keyspaces, nil
}

func (ml *MergeLog) resolveWriteTimestamps(ctx context.Context, db *sql.DB) error {
	// prepared once, as they run for every row with write timestamps or an expiration
	nextStmt, err := db.PrepareContext(ctx, "SELECT rowid, key, value, version, expires_at, metadata FROM kvs where (length(metadata) OR expires_at IS NOT NULL) > 0 AND rowid > ? ORDER BY ROWID LIMIT 1")
	if err != nil {
		return fmt.Errorf("preparing next statement: %w", err)
	}
	defer func() {
		if closeErr := nextStmt.Close(); closeErr != nil {
			slog.ErrorContext(ctx, "err closing next statement",
				"err", closeErr)
		}
	}()

	updateStmt, err := db.PrepareContext(ctx, `UPDATE kvs SET value = ?, metadata = null, expires_at = ? WHERE rowid = ?`)
	if err != nil {
		return fmt.Errorf("preparing update statement: %w", err)
	}
	defer func() {
		if err := updateStmt.Close(); err != nil {
			slog.ErrorContext(ctx, "err closing update statement",
				"err", err)
		}
	}()

	var lastId *int
	for {
		var row *sql.Row
		if lastId != nil {
			row = nextStmt.QueryRowContext(ctx, *lastId)
		} else {
			row = db.QueryRowContext(ctx, "SELECT rowid, key, value, version, expires_at, metadata FROM kvs where length(metadata) > 0 OR expires_at IS NOT NULL ORDER BY ROWID LIMIT 1")
		}

		var id int
		var key string
		var value []byte
		var version uint64
		var expiresAt sql.NullString
		var metadataRaw []byte
		if err := row.Scan(&id, &key, &value, &version, &expiresAt, &metadataRaw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("scanning kv: %w", err)
		}
		lastId = &id

		wasCompressed := compression.IsCompressed(value)
		if wasCompressed {
			val, err := compression.Decompress(value)
			if err != nil {
				return fmt.Errorf("decompressing value of key %s: %w", key, err)
			}
			value = val.B
		}

		if metadataRaw != nil {
			var metadata storage.KVMetadata
			if err := cbor.Unmarshal(metadataRaw, &metadata); err != nil {
				return fmt.Errorf("unmarshaling metadata: %w", err)
			}

			t, err := ml.changelogClient.GetWriteTimestampByVersion(ctx, version)
			if err != nil {
				return fmt.Errorf("fetching server timestamps for version (%d): %w", version, err)
			}

			for _, timestampPath := range metadata.WriteTimestampPaths {
				set, err := sjson.SetBytes(value, timestampPath, t.Format(time.RFC3339))
				if err != nil {
					return fmt.Errorf("setting server timestamp for path(%s): %w", timestampPath, err)
				}
				value = set
			}
		}

		var updatesExpireAt *string
		if expiresAt.Valid {
			t, err := expiremarker.FromStorage(expiresAt.String, func() (*time.Time, error) {
				return ml.changelogClient.GetWriteTimestampByVersion(ctx, version)
			})
			if err != nil {
				return err
			}

			if t == nil {
				log.Panic("BUG: time should not be nil")
			}

			updatesExpireAt = new(expiremarker.ToStorage(expiremarker.ExpireMarker{
				Time: t,
			}))
		}

		// an uncompressed value stays as it is, compression can be disabled.
		// A compressed one can become too small once its write timestamps are resolved
		if !wasCompressed || !compression.ShouldCompress(value) {
			if _, err := updateStmt.ExecContext(ctx, value, updatesExpireAt, lastId); err != nil {
				return fmt.Errorf("updating set timestamps for key(%s): %w", key, err)
			}
			continue
		}

		compressed, err := compression.Compress(value)
		if err != nil {
			return fmt.Errorf("compressing value: %w", err)
		}

		_, err = updateStmt.ExecContext(ctx, compressed.B, updatesExpireAt, lastId)
		compressed.Reuse()
		if err != nil {
			return fmt.Errorf("updating set timestamps for key(%s): %w", key, err)
		}
	}
}

// expire turns the expired keys into deletes one row at a time, rather than all at once, to avoid consuming excessive memory;
// a delete, unlike dropping the row, also removes the older value of the key from the blocks.
// Runs after resolveWriteTimestamps, so every expires_at is an absolute time
func (ml *MergeLog) expire(ctx context.Context, db *sql.DB, expiredBefore time.Time) error {
	ctx, span := ml.tracer.Start(ctx, "ExpireLog")
	defer span.End()

	// prepared once, as they run for every expiring row
	nextStmt, err := db.PrepareContext(ctx, "SELECT rowid, expires_at FROM kvs WHERE rowid > ? AND expires_at IS NOT NULL ORDER BY rowid LIMIT 1")
	if err != nil {
		return fmt.Errorf("preparing next statement: %w", err)
	}
	defer func() {
		if closeErr := nextStmt.Close(); closeErr != nil {
			slog.ErrorContext(ctx, "err closing next statement",
				"err", closeErr)
		}
	}()

	deleteStmt, err := db.PrepareContext(ctx, `UPDATE kvs SET is_deleted = 1, value = NULL, expires_at = NULL WHERE rowid = ?`)
	if err != nil {
		return fmt.Errorf("preparing delete statement: %w", err)
	}
	defer func() {
		if err := deleteStmt.Close(); err != nil {
			slog.ErrorContext(ctx, "err closing delete statement",
				"err", err)
		}
	}()

	var lastId *int64
	for {
		var row *sql.Row
		if lastId != nil {
			row = nextStmt.QueryRowContext(ctx, *lastId)
		} else {
			row = db.QueryRowContext(ctx, "SELECT rowid, expires_at FROM kvs WHERE expires_at IS NOT NULL ORDER BY rowid LIMIT 1")
		}

		var id int64
		var expiresAt string
		if err := row.Scan(&id, &expiresAt); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("querying: %w", err)
		}
		lastId = &id

		if !expiredBefore.After(expiremarker.ResolveTime(expiresAt)) {
			continue
		}

		if _, err := deleteStmt.ExecContext(ctx, id); err != nil {
			return fmt.Errorf("marking expired kv as deleted (%d): %w", id, err)
		}
	}
}
