package changelog

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"strings"

	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/compression"
	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/extendedsqlite/table"
	"github.com/0xB1a60/morodb/internal/json"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

//go:embed write_kvs.sql
var writeKVSQL string

//go:embed write_metadata.sql
var writeMetadataSQL string

func writeLog(ctx context.Context, useCompression bool, filePath string, version uint64,
	metadataChange MetadataChange,
	kvSets []types.KVSet,
	blockSet *types.BlockSet) error {
	db, err := sql.Open("sqlite3", extendedsqlite.ConnectionParameters(filePath).
		WriteOnly().
		Build())
	if err != nil {
		return fmt.Errorf("opening log %s: %w", filePath, err)
	}

	closeDb := func() {
		if closeErr := db.Close(); closeErr != nil {
			slog.ErrorContext(ctx, "err closing writelog",
				"err", closeErr)
		}
	}

	// single writer only
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		closeDb()
		return fmt.Errorf("starting transaction: %w", err)
	}

	if err = fillLog(ctx, tx, useCompression, version, metadataChange, kvSets, blockSet); err != nil {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			slog.ErrorContext(ctx, "err rollbacking transaction",
				"err", rollbackErr)
		}
		closeDb()
		return err
	}

	if err = tx.Commit(); err != nil {
		closeDb()

		// a cancelled context rolls the transaction back, then Commit reports ErrTxDone instead of the cancellation
		if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, sql.ErrTxDone) {
			err = ctxErr
		}
		return fmt.Errorf("committing transaction: %w", err)
	}

	if err = db.Close(); err != nil {
		return fmt.Errorf("closing log: %w", err)
	}
	return nil
}

func fillLog(ctx context.Context, tx *sql.Tx, useCompression bool, version uint64,
	metadataChange MetadataChange,
	kvSets []types.KVSet,
	blockSet *types.BlockSet) error {
	pragmas := extendedsqlite.Pragmas().Build()
	if _, err := tx.ExecContext(ctx, pragmas); err != nil {
		return fmt.Errorf("applying pragmas(%s): %w", pragmas, err)
	}

	if _, err := tx.ExecContext(ctx, strings.Join([]string{writeKVSQL, writeMetadataSQL}, "; ")); err != nil {
		return fmt.Errorf("executing query while opening log: %w", err)
	}

	if len(kvSets) != 0 {
		if err := insertKVs(ctx, tx, useCompression, version, kvSets); err != nil {
			return err
		}
	}

	if blockSet != nil {
		if err := insertBlocks(ctx, tx, blockSet); err != nil {
			return err
		}
	}
	return insertMetadata(ctx, tx, version, metadataChange)
}

func insertKVs(ctx context.Context, tx *sql.Tx, useCompression bool, version uint64, kvSets []types.KVSet) error {
	insertStmt, err := tx.PrepareContext(ctx, `INSERT INTO kvs (keyspace, key, value, is_deleted, version, expires_at, metadata) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("creating insert statement: %w", err)
	}

	deleteStmt, err := tx.PrepareContext(ctx, `INSERT INTO kvs (keyspace, key, is_deleted, version) VALUES (?, ?, true, ?)`)
	if err != nil {
		return fmt.Errorf("creating delete statement: %w", err)
	}

	for _, change := range kvSets {
		if change.IsDeleted {
			_, err = deleteStmt.ExecContext(ctx, change.Keyspace, change.Key, version)
			if err != nil {
				return fmt.Errorf("executing delete statement: %w", err)
			}
			continue
		}

		analysis, analyzeErr := json.Analyze(change.Value)
		if analyzeErr != nil {
			log.Panicf("BUG: the markers in the value of %s/%s are not validated: %v", change.Keyspace, change.Key, analyzeErr)
		}

		value, versionErr := json.SetWriteVersion(change.Value, analysis.WriteVersionPaths, version)
		if versionErr != nil {
			log.Panicf("BUG: setting write version in the value of %s/%s: %v", change.Keyspace, change.Key, versionErr)
		}

		var metadataB []byte
		if len(analysis.WriteTimestampPaths) != 0 {
			metadata := storage.KVMetadata{
				WriteTimestampPaths: analysis.WriteTimestampPaths,
			}
			metadataRaw, encodeErr := metadata.Encode()
			if encodeErr != nil {
				return encodeErr
			}
			metadataB = metadataRaw
		}

		var expiresAt *string
		if change.ExpiresAt != nil {
			expiresAt = new(expiremarker.ToStorage(*change.ExpiresAt))
		}

		releaseValue := func() {}
		if useCompression && compression.ShouldCompress(value) {
			compressed, compressErr := compression.Compress(value)
			if compressErr != nil {
				return fmt.Errorf("compressing value: %w", compressErr)
			}
			value = compressed.B
			releaseValue = compressed.Reuse
		}

		_, err = insertStmt.ExecContext(ctx, change.Keyspace, change.Key, value, change.IsDeleted, version, expiresAt, metadataB)
		releaseValue()
		if err != nil {
			return fmt.Errorf("executing insert statement: %w", err)
		}
	}

	if err = insertStmt.Close(); err != nil {
		return fmt.Errorf("closing insert statement: %w", err)
	}

	if err = deleteStmt.Close(); err != nil {
		return fmt.Errorf("closing delete statement: %w", err)
	}
	return nil
}

func insertBlocks(ctx context.Context, tx *sql.Tx, blockSet *types.BlockSet) error {
	if _, err := tx.ExecContext(ctx, table.Blocks); err != nil {
		return fmt.Errorf("creating blocks table: %w", err)
	}

	insertStmt, err := tx.PrepareContext(ctx, `INSERT INTO blocks (keyspace, name, keyspace_path, checksum, index_checksum, count, expiring_count, low, high) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("creating block statement: %w", err)
	}

	for _, block := range blockSet.Blocks {
		_, err = insertStmt.ExecContext(ctx, block.Keyspace, block.Name, block.KeyspacePath, block.Checksum, block.IndexChecksum, block.Count, block.ExpiringCount, block.Low, block.High)
		if err != nil {
			return fmt.Errorf("executing block statement: %w", err)
		}
	}

	if err = insertStmt.Close(); err != nil {
		return fmt.Errorf("closing insert statement: %w", err)
	}
	return nil
}

func insertMetadata(ctx context.Context, tx *sql.Tx, version uint64, metadataChange MetadataChange) error {
	metadataStmt, err := tx.PrepareContext(ctx, `INSERT INTO metadata (field, version, value) VALUES (?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("creating insert statement: %w", err)
	}

	for k, v := range metadataChange.ToDatabase() {
		if _, err = metadataStmt.ExecContext(ctx, k, version, v); err != nil {
			return fmt.Errorf("executing insert statement: %w", err)
		}
	}

	if err = metadataStmt.Close(); err != nil {
		return fmt.Errorf("closing insert statement: %w", err)
	}
	return nil
}
