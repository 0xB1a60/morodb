package presenceiter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
)

type logChecker struct {
	changelogStorage *storage.Storage
	changelogClient  *changelog.Client

	// latestChangeStmt reads the latest change of a key, prepared once as it runs for every key of the blocks
	latestChangeStmt *sql.Stmt

	keyspace string

	// the log changes checked are in (lowVersion, highVersion]
	lowVersion  uint64
	highVersion uint64
}

func openLogChecker(ctx context.Context, lowVersion uint64, highVersion uint64, keyspace string, changelogClient *changelog.Client) (*logChecker, error) {
	changelogStorage := changelogClient.Storage()

	latestChangeStmt, err := createLatestChangeStatement(ctx, changelogStorage.DB())
	if err != nil {
		return nil, fmt.Errorf("preparing latest change statement: %w", err)
	}

	return &logChecker{
		changelogStorage: changelogStorage,
		changelogClient:  changelogClient,
		latestChangeStmt: latestChangeStmt,
		keyspace:         keyspace,
		lowVersion:       lowVersion,
		highVersion:      highVersion,
	}, nil
}

func createLatestChangeStatement(ctx context.Context, db *sql.DB) (*sql.Stmt, error) {
	latestChangeQuery := `SELECT version, is_deleted, expires_at
FROM kvs
WHERE (version > ?1 AND version <= ?2) AND keyspace = ?3 AND key = ?4
ORDER BY version DESC
LIMIT 1`
	return db.PrepareContext(ctx, latestChangeQuery)
}

func (c *logChecker) Close() error {
	return c.latestChangeStmt.Close()
}

// isDeletedOrExpired reports whether the latest change of the key in the log is a delete or has expired.
// Returns false when the log has no change for the key.
func (c *logChecker) isDeletedOrExpired(ctx context.Context, serverTime time.Time, key string) (bool, error) {
	c.changelogStorage.MarkRead()

	row := c.latestChangeStmt.QueryRowContext(ctx, c.lowVersion, c.highVersion, c.keyspace, key)

	var version uint64
	var isDeleted bool
	var marker sql.NullString
	if err := row.Scan(&version, &isDeleted, &marker); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("reading latest change of %q: %w", key, err)
	}

	if isDeleted {
		return true, nil
	}

	if !marker.Valid {
		return false, nil
	}

	_, isExpired, err := expiremarker.IsExpired(marker.String, func() (*time.Time, error) {
		return c.changelogClient.GetWriteTimestampByVersion(ctx, version)
	}, serverTime)
	if err != nil {
		return false, fmt.Errorf("resolving expiry of %q: %w", key, err)
	}
	return isExpired, nil
}
