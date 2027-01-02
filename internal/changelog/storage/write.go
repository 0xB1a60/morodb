package storage

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/primitive"
)

//go:embed write_blocks.sql
var writeBlocksSQL string

func (s *Storage) Add(ctx context.Context, filePath string, applyBlocks bool, hasVectors bool) error {
	s.metrics.markWrite(ctx)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	dbSql := addFromDatabase(filePath, applyBlocks, hasVectors)
	if _, err := s.db.ExecContext(ctx, dbSql); err != nil {
		return fmt.Errorf("adding log: %w", err)
	}
	return nil
}

// addFromDatabase adds the documents and their vectors in one transaction, so a document is never visible without them
func addFromDatabase(filePath string, applyBlocks bool, hasVectors bool) string {
	blocksSql := ""
	if applyBlocks {
		blocksSql = writeBlocksSQL
	}

	vectorsSql := ""
	if hasVectors {
		vectorsSql = `INSERT INTO main.vectors (keyspace, key, version, path, vector)
SELECT keyspace, key, version, path, vector
FROM other.vectors
WHERE true
ON CONFLICT(keyspace, key, version, path) DO NOTHING;`
	}

	return extendedsqlite.ExecuteFromAttachedDatabase(filePath, fmt.Sprintf(`
BEGIN;

INSERT INTO main.kvs (keyspace, key, value, is_deleted, version, expires_at, metadata)
SELECT o.keyspace, o.key, o.value, o.is_deleted, o.version, o.expires_at, o.metadata
FROM other.kvs AS o
WHERE true
ON CONFLICT(keyspace, key, version) DO NOTHING;

%s

%s

INSERT INTO main.metadata (field, version, value)
SELECT field, version, value
FROM other.metadata
WHERE true
ON CONFLICT(field) DO UPDATE SET
    version   = excluded.version,
    value     = excluded.value
WHERE excluded.version > metadata.version;

COMMIT;`, vectorsSql, blocksSql))
}

func (s *Storage) PersistWriteTimestamps(ctx context.Context, values map[uint64]time.Time) error {
	ctx, span := s.tracer.Start(ctx, "PersistWriteTimestamps")
	defer span.End()

	s.metrics.markWrite(ctx)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	stmt, err := s.db.PrepareContext(ctx, `INSERT OR IGNORE INTO write_timestamps (version, value) VALUES (?1, ?2)`)
	if err != nil {
		return primitive.ReportSpan(span,
			fmt.Errorf("preparing timestamp statement: %w", err))
	}

	for k, v := range values {
		// seconds because the Last-Modified header of HEAD and GET has whole seconds
		_, err = stmt.ExecContext(ctx, k, v.Unix())
		if err != nil {
			return primitive.ReportSpan(span,
				errors.Join(fmt.Errorf("inserting write_timestamp(%d:%d): %w", k, v.Unix(), err), stmt.Close()))
		}
	}

	if err = stmt.Close(); err != nil {
		return primitive.ReportSpan(span,
			fmt.Errorf("closing statement: %w", err))
	}
	return nil
}
