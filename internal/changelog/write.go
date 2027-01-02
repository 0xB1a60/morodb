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
	"github.com/0xB1a60/morodb/internal/vector"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

//go:embed write_kvs.sql
var writeKVSQL string

//go:embed write_metadata.sql
var writeMetadataSQL string

// writeLog returns the size of the vectors in the log
func writeLog(ctx context.Context, useCompression bool, filePath string, version uint64,
	metadataChange MetadataChange,
	kvSets []types.KVSet,
	blockSet *types.BlockSet) (int, error) {
	db, err := sql.Open("sqlite3", extendedsqlite.ConnectionParameters(filePath).
		WriteOnly().
		Build())
	if err != nil {
		return 0, fmt.Errorf("opening log %s: %w", filePath, err)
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
		return 0, fmt.Errorf("starting transaction: %w", err)
	}

	vectorsSize, err := fillLog(ctx, tx, useCompression, version, metadataChange, kvSets, blockSet)
	if err != nil {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			slog.ErrorContext(ctx, "err rollbacking transaction",
				"err", rollbackErr)
		}
		closeDb()
		return 0, err
	}

	if err = tx.Commit(); err != nil {
		closeDb()

		// a cancelled context rolls the transaction back, then Commit reports ErrTxDone instead of the cancellation
		if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, sql.ErrTxDone) {
			err = ctxErr
		}
		return 0, fmt.Errorf("committing transaction: %w", err)
	}

	if err = db.Close(); err != nil {
		return 0, fmt.Errorf("closing log: %w", err)
	}
	return vectorsSize, nil
}

func fillLog(ctx context.Context, tx *sql.Tx, useCompression bool, version uint64,
	metadataChange MetadataChange,
	kvSets []types.KVSet,
	blockSet *types.BlockSet) (int, error) {
	pragmas := extendedsqlite.Pragmas().Build()
	if _, err := tx.ExecContext(ctx, pragmas); err != nil {
		return 0, fmt.Errorf("applying pragmas(%s): %w", pragmas, err)
	}

	if _, err := tx.ExecContext(ctx, strings.Join([]string{writeKVSQL, writeMetadataSQL}, "; ")); err != nil {
		return 0, fmt.Errorf("executing query while opening log: %w", err)
	}

	vectors := &vectorInserter{tx: tx, version: version}
	if len(kvSets) != 0 {
		if err := insertKVs(ctx, tx, useCompression, version, kvSets, vectors); err != nil {
			return 0, err
		}
	}

	if blockSet != nil {
		if err := insertBlocks(ctx, tx, blockSet); err != nil {
			return 0, err
		}
	}
	return vectors.size, insertMetadata(ctx, tx, version, metadataChange)
}

func insertKVs(ctx context.Context, tx *sql.Tx, useCompression bool, version uint64, kvSets []types.KVSet,
	vectors *vectorInserter) error {
	insertStmt, err := tx.PrepareContext(ctx, `INSERT INTO kvs (keyspace, key, value, is_deleted, version, expires_at, metadata) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7)`)
	if err != nil {
		return fmt.Errorf("creating insert statement: %w", err)
	}

	deleteStmt, err := tx.PrepareContext(ctx, `INSERT INTO kvs (keyspace, key, is_deleted, version) VALUES (?1, ?2, true, ?3)`)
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

		value, vectorsErr := json.SetVectors(value, analysis.Vectors)
		if vectorsErr != nil {
			log.Panicf("BUG: setting vectors in the value of %s/%s: %v", change.Keyspace, change.Key, vectorsErr)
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

		if err = vectors.insert(ctx, change.Keyspace, change.Key, analysis.Vectors); err != nil {
			return err
		}
	}

	if err = vectors.close(); err != nil {
		return err
	}

	if err = insertStmt.Close(); err != nil {
		return fmt.Errorf("closing insert statement: %w", err)
	}

	if err = deleteStmt.Close(); err != nil {
		return fmt.Errorf("closing delete statement: %w", err)
	}
	return nil
}

// vectorInserter creates the table with the first vector, as most writes have none
type vectorInserter struct {
	tx      *sql.Tx
	version uint64

	stmt *sql.Stmt
	size int
}

func (v *vectorInserter) insert(ctx context.Context, keyspace, key string, vectors []json.Vector) error {
	for _, item := range vectors {
		if v.stmt == nil {
			if _, err := v.tx.ExecContext(ctx, table.Vectors); err != nil {
				return fmt.Errorf("creating vectors table: %w", err)
			}

			stmt, err := v.tx.PrepareContext(ctx, `INSERT INTO vectors (keyspace, key, version, path, vector) VALUES (?1, ?2, ?3, ?4, ?5)`)
			if err != nil {
				return fmt.Errorf("creating vector statement: %w", err)
			}
			v.stmt = stmt
		}

		vectorPath := vector.FormatPath(item.Path)
		if _, err := v.stmt.ExecContext(ctx, keyspace, key, v.version, vectorPath, item.Encoded); err != nil {
			return fmt.Errorf("executing vector statement: %w", err)
		}
		v.size += len(keyspace) + len(key) + len(vectorPath) + len(item.Encoded)
	}
	return nil
}

func (v *vectorInserter) close() error {
	if v.stmt == nil {
		return nil
	}
	if err := v.stmt.Close(); err != nil {
		return fmt.Errorf("closing vector statement: %w", err)
	}
	return nil
}

func insertBlocks(ctx context.Context, tx *sql.Tx, blockSet *types.BlockSet) error {
	if _, err := tx.ExecContext(ctx, table.Blocks); err != nil {
		return fmt.Errorf("creating blocks table: %w", err)
	}

	insertStmt, err := tx.PrepareContext(ctx, `INSERT INTO blocks (keyspace, name, keyspace_path, checksum, index_checksum, count, expiring_count, low, high) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9)`)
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
	metadataStmt, err := tx.PrepareContext(ctx, `INSERT INTO metadata (field, version, value) VALUES (?1, ?2, ?3)`)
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
