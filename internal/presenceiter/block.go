package presenceiter

import (
	"context"
	"database/sql"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
)

type blockCursor struct {
	readBlock *block.ReadBlock

	rows *sql.Rows

	released atomic.Bool
	release  func()
}

func openBlockCursor(ctx context.Context, readBlock *block.ReadBlock) (*blockCursor, error) {
	db, release, err := readBlock.DB(ctx)
	if err != nil {
		return nil, err
	}

	readBlock.MarkRead()

	rows, err := db.QueryContext(ctx, `SELECT key, expires_at FROM kvs ORDER BY key`) //nolint:rowserrcheck // checked in next
	if err != nil {
		release()
		return nil, err
	}

	return &blockCursor{
		readBlock: readBlock,
		rows:      rows,
		release:   release,
	}, nil
}

// next returns the next key that has not expired, ok is false once the block has no rows left.
func (c *blockCursor) next(serverTime time.Time) (string, bool, error) {
	for c.rows.Next() {
		c.readBlock.MarkRead()

		var key string
		var marker sql.NullString

		if err := c.rows.Scan(&key, &marker); err != nil {
			return "", false, fmt.Errorf("scanning block row: %w", err)
		}

		if marker.Valid &&
			serverTime.After(expiremarker.ResolveTime(marker.String)) {
			continue
		}
		return key, true, nil
	}

	// rows.Next also returns false on an error (a cancelled context, an I/O error),
	// without checking Err a partially read block looks like a block without live keys
	if err := c.rows.Err(); err != nil {
		return "", false, fmt.Errorf("reading block: %w", err)
	}
	return "", false, nil
}

func (c *blockCursor) Close() error {
	if !c.released.Swap(true) {
		c.release()
	}

	return c.rows.Close()
}
