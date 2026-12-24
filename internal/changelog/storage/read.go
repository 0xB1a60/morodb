package storage

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/0xB1a60/morodb/internal/compression"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

//go:embed read_estimate_content_size.sql
var estimateContentSizeSQL string

type Change struct {
	Keyspace string
	Key      string

	Value []byte // use direct []byte instead of types.JSON as it requires custom method

	Version   uint64
	IsDeleted bool

	Metadata  []byte
	ExpiresAt *string
}

type KeyChange struct {
	Keyspace string
	Key      string

	Version   uint64
	IsDeleted bool

	ExpiresAt *string
}

type BlockFile struct {
	Keyspace     string
	Name         string
	KeyspacePath string
	Checksum     string

	IndexChecksum *string

	Count         uint64
	ExpiringCount uint64

	Low  string
	High string
}

type KVMetadata struct {
	WriteTimestampPaths []string `cbor:"1,keyasint"`
}

func (s *Storage) Get(ctx context.Context, lowVersion uint64, highVersion uint64, keys []types.KVGet) ([]Change, error) {
	s.metrics.markRead(ctx)

	rows, err := s.queryLatestChanges(ctx, &s.statements, changeColumns, lowVersion, highVersion, keys)
	if err != nil {
		return nil, fmt.Errorf("querying latest changes: %w", err)
	}

	result := make([]Change, 0, len(keys))
	var value sql.RawBytes
	for rows.Next() {
		c, err := scanChange(rows, &value)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("reading latest changes: %w", err), rows.Close())
		}
		result = append(result, c)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating log: %w", err)
	}

	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("closing rows: %w", err)
	}

	return result, nil
}

func (s *Storage) GetBetweenVersions(ctx context.Context, lowVersion, highVersion uint64, keyspace *string, keys []types.KVGet) ([]Change, error) {
	s.metrics.markRead(ctx)

	q := "SELECT " + changeColumns + " FROM kvs k WHERE k.version > ? AND k.version <= ?"
	args := []any{lowVersion, highVersion}
	if len(keys) != 0 {
		placeholders := make([]string, 0, len(keys))
		for _, k := range keys {
			placeholders = append(placeholders, "(?, ?)")
			args = append(args, k.Keyspace, k.Key)
		}
		q += fmt.Sprintf(" AND (keyspace, key) IN (%s)", strings.Join(placeholders, ","))
	} else if keyspace != nil {
		args = append(args, *keyspace)
		q += " AND keyspace = ?"
	}
	// changes of the same key must be delivered oldest first, a filter on keyspace or keys reads through an index
	// in (keyspace, key, version DESC) order otherwise
	q += " ORDER BY k.version"

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("querying versioned log: %w", err)
	}

	result := make([]Change, 0)
	var value sql.RawBytes
	for rows.Next() {
		c, err := scanChange(rows, &value)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("reading changes between versions: %w", err), rows.Close())
		}
		result = append(result, c)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating changes between versions: %w", err)
	}

	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("closing rows: %w", err)
	}

	return result, nil
}

// changedKeysQuery is answered from the index alone, the values are not read
const changedKeysQuery = "SELECT keyspace, key FROM kvs WHERE version > ? AND version <= ?"

// ForEachChangedKey calls fn with the keys changed between the versions, a key changed more than once is repeated
func (s *Storage) ForEachChangedKey(ctx context.Context, lowVersion, highVersion uint64, fn func(key types.KVGet)) error {
	s.metrics.markRead(ctx)

	rows, err := s.db.QueryContext(ctx, changedKeysQuery, lowVersion, highVersion)
	if err != nil {
		return fmt.Errorf("querying changed keys: %w", err)
	}

	for rows.Next() {
		var key types.KVGet
		if err := rows.Scan(&key.Keyspace, &key.Key); err != nil {
			return errors.Join(fmt.Errorf("scanning changed keys: %w", err), rows.Close())
		}
		fn(key)
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterating changed keys: %w", err)
	}

	if err := rows.Close(); err != nil {
		return fmt.Errorf("closing rows: %w", err)
	}
	return nil
}

// scanChange scans a row of changeColumns, value is the buffer the raw value is scanned into, reused between rows
func scanChange(rows *sql.Rows, value *sql.RawBytes) (Change, error) {
	var compressionType compression.Type
	var expiresAt sql.NullString

	var c Change
	if err := rows.Scan(&c.Keyspace, &c.Key, &compressionType, value, &c.Version, &c.IsDeleted, &expiresAt, &c.Metadata); err != nil {
		return Change{}, fmt.Errorf("scanning: %w", err)
	}

	if expiresAt.Valid {
		c.ExpiresAt = &expiresAt.String
	}

	if compressionType == compression.None {
		c.Value = append([]byte(nil), *value...)
		return c, nil
	}

	val, err := compression.Decompress(*value, compressionType)
	if err != nil {
		return Change{}, fmt.Errorf("decompressing value of %s/%s: %w", c.Keyspace, c.Key, err)
	}
	c.Value = val.B
	return c, nil
}

func (s *Storage) GetKeyVersioned(ctx context.Context, keyspace string, key string, version uint64) (*Change, error) {
	s.metrics.markRead(ctx)

	row := s.keyVersionedStmt.QueryRowContext(ctx, keyspace, key, version)

	var compressionType compression.Type
	var expiresAt sql.NullString

	var c Change
	if err := row.Scan(&compressionType, &c.Value, &c.Version, &c.IsDeleted, &expiresAt, &c.Metadata); err != nil {
		return nil, fmt.Errorf("scanning versioned change: %w", err)
	}

	if expiresAt.Valid {
		c.ExpiresAt = &expiresAt.String
	}

	if compressionType != compression.None {
		val, err := compression.Decompress(c.Value, compressionType)
		if err != nil {
			return nil, fmt.Errorf("decompressing value of %s/%s: %w", keyspace, key, err)
		}
		c.Value = val.B
	}

	return &c, nil
}

func (s *Storage) GetKeys(ctx context.Context, lowVersion uint64, highVersion uint64, keys []types.KVGet) ([]KeyChange, error) {
	s.metrics.markRead(ctx)

	rows, err := s.queryLatestChanges(ctx, &s.keysOnlyStatements, keyChangeColumns, lowVersion, highVersion, keys)
	if err != nil {
		return nil, fmt.Errorf("querying latest keys: %w", err)
	}

	result := make([]KeyChange, 0, len(keys))
	for rows.Next() {
		var c KeyChange

		var expiresAt sql.NullString

		if err := rows.Scan(&c.Keyspace, &c.Key, &c.Version, &c.IsDeleted, &expiresAt); err != nil {
			return nil, errors.Join(fmt.Errorf("scanning latest keys: %w", err), rows.Close())
		}

		if expiresAt.Valid {
			c.ExpiresAt = &expiresAt.String
		}

		result = append(result, c)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating latest keys: %w", err)
	}

	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("closing rows: %w", err)
	}

	return result, nil
}

func (s *Storage) GetBlockFiles(ctx context.Context) ([]BlockFile, error) {
	s.metrics.markRead(ctx)

	rows, err := s.db.QueryContext(ctx, `SELECT keyspace, name, keyspace_path, checksum, index_checksum, count, expiring_count, low, high FROM blocks`)
	if err != nil {
		return nil, fmt.Errorf("querying blocks: %w", err)
	}

	values := make([]BlockFile, 0)
	for rows.Next() {
		var blockFile BlockFile
		var indexChecksum sql.NullString

		if err = rows.Scan(&blockFile.Keyspace, &blockFile.Name, &blockFile.KeyspacePath, &blockFile.Checksum, &indexChecksum, &blockFile.Count, &blockFile.ExpiringCount, &blockFile.Low, &blockFile.High); err != nil {
			return nil, errors.Join(fmt.Errorf("scanning blocks: %w", err), rows.Close())
		}

		if indexChecksum.Valid {
			blockFile.IndexChecksum = &indexChecksum.String
		}

		values = append(values, blockFile)
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating blocks: %w", err)
	}

	if err = rows.Close(); err != nil {
		return nil, fmt.Errorf("closing blocks: %w", err)
	}
	return values, nil
}

const (
	changeColumns    = "k.keyspace, k.key, k.compression, k.value, k.version, k.is_deleted, k.expires_at, k.metadata"
	keyChangeColumns = "k.keyspace, k.key, k.version, k.is_deleted, k.expires_at"
)

func latestChangesQuery(columns string, keysCount int) string {
	return fmt.Sprintf(`SELECT %s
FROM (VALUES %s) q
JOIN kvs k ON k.rowid = (
    SELECT rowid
    FROM kvs
    WHERE keyspace = q.column1 AND key = q.column2 AND version > ? AND version <= ?
    ORDER BY version DESC
    LIMIT 1
)`, columns, strings.TrimSuffix(strings.Repeat("(?, ?),", keysCount), ","))
}

func latestChangesArgs(lowVersion uint64, highVersion uint64, keys []types.KVGet) []any {
	args := make([]any, 0, len(keys)*2+2)
	for _, k := range keys {
		args = append(args, k.Keyspace, k.Key)
	}
	return append(args, lowVersion, highVersion)
}

// queryLatestChanges selects the columns of the latest change of every key in the version range,
// through the prepared statement for the number of keys when there is one
func (s *Storage) queryLatestChanges(ctx context.Context, statements *[maxPreparedKeys + 1]*sql.Stmt, columns string,
	lowVersion uint64, highVersion uint64, keys []types.KVGet) (*sql.Rows, error) {
	args := latestChangesArgs(lowVersion, highVersion, keys)
	if len(keys) > 0 && len(keys) <= maxPreparedKeys {
		return statements[len(keys)].QueryContext(ctx, args...)
	}
	return s.db.QueryContext(ctx, latestChangesQuery(columns, len(keys)), args...)
}

func (s *Storage) GetEstimateContentSize(ctx context.Context, lowVersion uint64, highVersion uint64) (int64, error) {
	var total int64
	err := s.db.QueryRowContext(ctx, estimateContentSizeSQL, lowVersion, highVersion).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("querying kv bytes: %w", err)
	}
	return total, nil
}

func (s *Storage) LoadWriteTimestamp(ctx context.Context, version uint64) (*time.Time, error) {
	s.metrics.markRead(ctx)

	row := s.writeTimestampStmt.QueryRowContext(ctx, version)

	var raw int64
	if err := row.Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("scanning write_timestamps: %w", err)
	}
	return new(time.Unix(raw, 0).UTC()), nil
}
