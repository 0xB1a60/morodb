package writeblock

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"github.com/0xB1a60/morodb/internal/compression"
)

// enableCompression compresses one row at a time, rather than all at once, to avoid consuming excessive memory
func (wb *Block) enableCompression(ctx context.Context) error {
	ctx, span := wb.tracer.Start(ctx, "EnableCompression")
	defer span.End()

	slog.DebugContext(ctx, "starting enable compressing logs")
	defer func() {
		slog.DebugContext(ctx, "completed enable compressing logs")
	}()

	// prepared once, as they run for every row
	nextStmt, err := wb.db.PrepareContext(ctx, "SELECT key, value FROM kvs WHERE key > ? ORDER BY key LIMIT 1")
	if err != nil {
		return fmt.Errorf("preparing next statement: %w", err)
	}
	defer func() {
		if closeErr := nextStmt.Close(); closeErr != nil {
			slog.ErrorContext(ctx, "err closing next statement",
				"err", closeErr)
		}
	}()

	updateStmt, err := wb.db.PrepareContext(ctx, `UPDATE kvs SET value = ?1 WHERE key = ?2`)
	if err != nil {
		return fmt.Errorf("preparing update statement: %w", err)
	}
	defer func() {
		if err := updateStmt.Close(); err != nil {
			slog.ErrorContext(ctx, "err closing update statement",
				"err", err)
		}
	}()

	var lastKey *string
	for {
		var row *sql.Row
		if lastKey != nil {
			row = nextStmt.QueryRowContext(ctx, *lastKey)
		} else {
			row = wb.db.QueryRowContext(ctx, "SELECT key, value FROM kvs ORDER BY key LIMIT 1")
		}

		var key string
		var content []byte
		if err := row.Scan(&key, &content); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			return fmt.Errorf("querying: %w", err)
		}
		lastKey = &key

		if compression.IsCompressed(content) || !compression.ShouldCompress(content) {
			continue
		}

		compressed, err := compression.Compress(content)
		if err != nil {
			return fmt.Errorf("compressing value: %w", err)
		}

		_, err = updateStmt.ExecContext(ctx, compressed.B, key)
		compressed.Reuse()
		if err != nil {
			return fmt.Errorf("updating compression for key(%s): %w", key, err)
		}
	}
	return nil
}

// disableCompression decompresses one row at a time, rather than all at once, to avoid consuming excessive memory
func (wb *Block) disableCompression(ctx context.Context) error {
	ctx, span := wb.tracer.Start(ctx, "DisableCompressionBlock")
	defer span.End()

	// prepared once, as they run for every compressed row.
	// 7B is '{', the filter is the same as compression.IsCompressed
	nextStmt, err := wb.db.PrepareContext(ctx, "SELECT key, value FROM kvs WHERE key > ? AND substr(value, 1, 1) <> x'7B' ORDER BY key LIMIT 1")
	if err != nil {
		return fmt.Errorf("preparing next statement: %w", err)
	}
	defer func() {
		if closeErr := nextStmt.Close(); closeErr != nil {
			slog.ErrorContext(ctx, "err closing next statement",
				"err", closeErr)
		}
	}()

	updateStmt, err := wb.db.PrepareContext(ctx, `UPDATE kvs SET value = ?1 WHERE key = ?2`)
	if err != nil {
		return fmt.Errorf("preparing update statement: %w", err)
	}
	defer func() {
		if err := updateStmt.Close(); err != nil {
			slog.ErrorContext(ctx, "err closing update statement",
				"err", err)
		}
	}()

	var lastKey *string
	for {
		var row *sql.Row
		if lastKey != nil {
			row = nextStmt.QueryRowContext(ctx, *lastKey)
		} else {
			row = wb.db.QueryRowContext(ctx, "SELECT key, value FROM kvs WHERE substr(value, 1, 1) <> x'7B' ORDER BY key LIMIT 1")
		}

		var key string
		var content []byte
		if err := row.Scan(&key, &content); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("querying: %w", err)
		}
		lastKey = &key

		decompress, err := compression.Decompress(content)
		if err != nil {
			return fmt.Errorf("decompressing: %w", err)
		}

		_, err = updateStmt.ExecContext(ctx, decompress.B, key)
		decompress.Reuse()
		if err != nil {
			return fmt.Errorf("updating compression for key(%s): %w", key, err)
		}
	}
}
