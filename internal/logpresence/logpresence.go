package logpresence

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/vtracker"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
)

// LogPresence determines whether a keyspace has a live key in the log, blocks are not checked.
type LogPresence struct {
	vtrackerClient  *vtracker.Client
	changelogClient *changelog.Client

	currentServerTime time.Time

	md changelog.StorageMetadata
}

func New(currentServerTime time.Time, md changelog.StorageMetadata, changelogClient *changelog.Client, vtrackerClient *vtracker.Client) *LogPresence {
	return &LogPresence{
		vtrackerClient:    vtrackerClient,
		changelogClient:   changelogClient,
		currentServerTime: currentServerTime,
		md:                md,
	}
}

// HasLiveKey iterates the latest non-deleted change of each key in the keyspace
// and returns true at the first one that has not expired.
func (l *LogPresence) HasLiveKey(ctx context.Context, keyspace string) (bool, error) {
	release := l.vtrackerClient.Add(l.md.Version)
	defer release()

	logStorage := l.changelogClient.Storage()
	logStorage.MarkRead()

	// The inner query reads the latest change of each key in a single index pass: with MAX(version) and GROUP BY,
	// SQLite fills the bare columns (expires_at, is_deleted) from the row holding the max version.
	// is_deleted = 0 drops the keys whose latest change is a delete.
	// ORDER BY only puts the NULL expires_at first: such a key never expires, so it ends the iteration on the first
	// row. The other values are raw markers in mixed formats, their order carries no meaning.
	rows, err := logStorage.DB().QueryContext(ctx, `SELECT version, expires_at
FROM (SELECT MAX(version) AS version, expires_at, is_deleted
      FROM kvs
      WHERE keyspace = ?1 AND version > ?2 AND version <= ?3
      GROUP BY key)
WHERE is_deleted = 0
ORDER BY expires_at`, keyspace, l.md.LowVersion, l.md.Version)
	if err != nil {
		return false, fmt.Errorf("querying kvs: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			slog.ErrorContext(ctx, "closing kvs rows",
				"keyspace", keyspace,
				"err", err)
		}
	}()

	for rows.Next() {
		var version uint64
		var expiresAtRaw sql.NullString

		if err := rows.Scan(&version, &expiresAtRaw); err != nil {
			return false, fmt.Errorf("scanning kvs: %w", err)
		}

		if !expiresAtRaw.Valid {
			return true, nil
		}

		_, isExpired, err := expiremarker.IsExpired(expiresAtRaw.String, func() (*time.Time, error) {
			return l.changelogClient.GetWriteTimestampByVersion(ctx, version)
		}, l.currentServerTime)
		if err != nil {
			return false, fmt.Errorf("resolving expires at: %w", err)
		}

		if !isExpired {
			return true, nil
		}
	}

	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("iterating kvs: %w", err)
	}
	return false, nil
}
