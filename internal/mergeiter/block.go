package mergeiter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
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
}

func openBlockCursor(ctx context.Context, readBlock *block.ReadBlock, opts Options) (*blockCursor, error) {
	q := `SELECT key, version, expires_at FROM kvs ORDER BY key`
	var args []any
	if opts.StartKey != nil {
		q = `SELECT key, version, expires_at FROM kvs WHERE key > ? ORDER BY key`
		args = []any{*opts.StartKey}
	}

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

	if err := c.rows.Scan(&c.key, &c.version, &expiresAt); err != nil {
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

func (c *blockCursor) value(ctx context.Context, key string) (*block.KV, error) {
	values, err := c.readBlock.Get(ctx, []string{key})
	if err != nil {
		return nil, fmt.Errorf("getting value for %q: %w", key, err)
	}

	if len(values) == 0 {
		log.Panicf("BUG: key does not exist: %s", key)
	}
	return &values[0], nil
}
