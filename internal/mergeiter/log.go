package mergeiter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/0xB1a60/morodb/internal/changelog/storage"
)

type logCursor struct {
	changelogStorage *storage.Storage

	rows *sql.Rows

	key       string
	version   uint64
	expiresAt *string
	deleted   bool

	// value, metadata and vectors are as stored and valid only until the cursor is advanced or closed
	value    sql.RawBytes
	metadata sql.RawBytes
	vectors  rowVectors

	exhausted bool
}

func openLogCursor(ctx context.Context, lowVersion uint64, changelogStorage *storage.Storage, opts Options) (*logCursor, error) {
	// next to MAX, the other columns are of the row with that version, also inside the columns of the vectors
	columns, args := vectorColumns(opts.VectorPaths, "v.keyspace = kvs.keyspace AND v.key = kvs.key AND v.version = kvs.version")
	q := `
SELECT key, MAX(version), expires_at, is_deleted, value, metadata` + columns + `
FROM kvs
WHERE version > ? AND keyspace = ?`
	args = append(args, lowVersion, opts.Keyspace)

	if opts.StartKey != nil {
		q += ` AND key > ?`
		args = append(args, *opts.StartKey)
	}
	if opts.MaxVersion != nil {
		q += ` AND version <= ?`
		args = append(args, *opts.MaxVersion)
	}

	q += `
GROUP BY key
ORDER BY key;`

	rows, err := changelogStorage.DB().QueryContext(ctx, q, args...) //nolint:rowserrcheck // checked in advance
	if err != nil {
		return nil, err
	}

	c := &logCursor{
		changelogStorage: changelogStorage,
		rows:             rows,
		vectors:          newRowVectors(opts.VectorPaths),
	}

	if err = c.advance(); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	return c, nil
}

func (c *logCursor) Close() error {
	return c.rows.Close()
}

func (c *logCursor) advance() error {
	if c.exhausted {
		return nil
	}

	if !c.rows.Next() {
		c.exhausted = true
		// Next also returns false on an error, such as a cancelled context,
		// without checking Err a partial result looks like a complete one
		return errors.Join(c.rows.Err(), c.rows.Close())
	}

	c.changelogStorage.MarkRead()

	var expiresAt sql.NullString

	if err := c.rows.Scan(c.vectors.scanArgs(&c.key, &c.version, &expiresAt, &c.deleted, &c.value, &c.metadata)...); err != nil {
		return fmt.Errorf("scanning log row: %w", err)
	}

	if expiresAt.Valid {
		c.expiresAt = &expiresAt.String
	} else {
		c.expiresAt = nil
	}
	return nil
}
