package mergeiter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/0xB1a60/morodb/internal/block"
)

type blockCursor struct {
	readBlock *block.ReadBlock

	exhausted bool
	released  atomic.Bool
	release   func()

	rows *sql.Rows

	key       string
	version   uint64
	expiresAt *string

	// value is as stored and valid only until the cursor is advanced or closed
	value   sql.RawBytes
	vectors rowVectors
}

// blockQuery returns the documents in the order of their keys. When all that can match need a vector, the vectors are
// searched first, and only the documents of the found ones are read
func blockQuery(opts Options) (string, []any) {
	columns, args := vectorColumns(opts.VectorPaths, "v.key = k.key")
	q := "SELECT k.key, k.value, k.version, k.expires_at" + columns

	if len(opts.RequiredVectors) != 0 {
		candidates, candidateArgs := candidatesQuery(opts.RequiredVectors, opts.StartKey)
		// CROSS JOIN keeps the order of the tables
		q += " FROM (" + candidates + ") c CROSS JOIN kvs k ON k.key = c.key ORDER BY c.key"
		return q, append(args, candidateArgs...)
	}

	q += " FROM kvs k"
	if opts.StartKey != nil {
		q += " WHERE k.key > ?"
		args = append(args, *opts.StartKey)
	}
	return q + " ORDER BY k.key", args
}

func openBlockCursor(ctx context.Context, readBlock *block.ReadBlock, opts Options) (*blockCursor, error) {
	q, args := blockQuery(opts)

	db, release, err := readBlock.DB(ctx)
	if err != nil {
		return nil, err
	}

	rows, err := db.QueryContext(ctx, q, args...) //nolint:rowserrcheck // checked in advance
	if err != nil {
		release()
		return nil, err
	}

	c := &blockCursor{
		readBlock: readBlock,
		rows:      rows,
		release:   release,
		vectors:   newRowVectors(opts.VectorPaths),
	}

	if err = c.advance(); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	return c, nil
}

func (c *blockCursor) advance() error {
	if c.exhausted {
		return nil
	}

	if !c.rows.Next() {
		c.exhausted = true
		// Next also returns false on an error, such as a cancelled context,
		// without checking Err a partial result looks like a complete one
		return errors.Join(c.rows.Err(), c.rows.Close())
	}

	c.readBlock.MarkRead()

	var expiresAt sql.NullString

	if err := c.rows.Scan(c.vectors.scanArgs(&c.key, &c.value, &c.version, &expiresAt)...); err != nil {
		return fmt.Errorf("scanning block row: %w", err)
	}

	if expiresAt.Valid {
		c.expiresAt = &expiresAt.String
	} else {
		c.expiresAt = nil
	}
	return nil
}

func (c *blockCursor) Close() error {
	if !c.released.Swap(true) {
		c.release()
	}

	return c.rows.Close()
}
