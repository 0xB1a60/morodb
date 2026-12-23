package table

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

func openMemory(t *testing.T) *sql.DB {
	t.Helper()

	db, err := sql.Open("sqlite3", "file::memory:?cache=private")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func exec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()

	_, err := db.ExecContext(context.Background(), query, args...)
	require.NoError(t, err)
}

func count(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()

	var n int
	require.NoError(t, db.QueryRowContext(context.Background(), query, args...).Scan(&n))
	return n
}

func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()

	return count(t, db, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?", name) == 1
}

func TestSchemasAreEmbedded(t *testing.T) {
	t.Parallel()

	for name, schema := range map[string]string{
		"Blocks":          Blocks,
		"Metadata":        Metadata,
		"WriteTimestamps": WriteTimestamps,
		"KVs":             KVs,
	} {
		t.Run(name, func(t *testing.T) {
			require.NotEmpty(t, strings.TrimSpace(schema))
			require.Contains(t, strings.ToUpper(schema), "CREATE TABLE IF NOT EXISTS")
		})
	}
}

func TestSchemas_CreateTheirTable(t *testing.T) {
	t.Parallel()

	for table, schema := range map[string]string{
		"blocks":           Blocks,
		"metadata":         Metadata,
		"write_timestamps": WriteTimestamps,
		"kvs":              KVs,
	} {
		t.Run(table, func(t *testing.T) {
			db := openMemory(t)

			exec(t, db, schema)

			require.True(t, tableExists(t, db, table))
		})
	}
}

func TestSchemas_AreIdempotent(t *testing.T) {
	t.Parallel()

	for name, schema := range map[string]string{
		"Blocks":          Blocks,
		"Metadata":        Metadata,
		"WriteTimestamps": WriteTimestamps,
		"KVs":             KVs,
	} {
		t.Run(name, func(t *testing.T) {
			db := openMemory(t)

			exec(t, db, schema)
			exec(t, db, schema)
		})
	}
}

// storage.go applies all of them in one statement list.
func TestSchemas_CanBeJoinedIntoOneStatementList(t *testing.T) {
	t.Parallel()

	db := openMemory(t)

	exec(t, db, strings.Join([]string{Metadata, Blocks, KVs, WriteTimestamps}, "; "))

	for _, name := range []string{"metadata", "blocks", "kvs", "write_timestamps"} {
		require.True(t, tableExists(t, db, name), name)
	}
}

func TestMetadata_SeedsInitialRows(t *testing.T) {
	t.Parallel()

	db := openMemory(t)
	exec(t, db, Metadata)

	rows, err := db.QueryContext(t.Context(), "SELECT field, version FROM metadata ORDER BY field")
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()

	got := map[string]int{}
	for rows.Next() {
		var field string
		var version int
		require.NoError(t, rows.Scan(&field, &version))
		got[field] = version
	}
	require.NoError(t, rows.Err())

	require.Equal(t, map[string]int{"_loading": 0, "block_version": 0, "version": 0}, got)
}

func TestMetadata_ReapplyingDoesNotResetValues(t *testing.T) {
	t.Parallel()

	db := openMemory(t)
	exec(t, db, Metadata)
	exec(t, db, "UPDATE metadata SET version = 42, value = '42' WHERE field = 'version'")

	exec(t, db, Metadata)

	require.Equal(t, 42, count(t, db, "SELECT version FROM metadata WHERE field = 'version'"))
	require.Equal(t, 3, count(t, db, "SELECT COUNT(*) FROM metadata"))
}

func TestMetadata_FieldIsUnique(t *testing.T) {
	t.Parallel()

	db := openMemory(t)
	exec(t, db, Metadata)

	_, err := db.ExecContext(t.Context(), "INSERT INTO metadata (field, version, value) VALUES ('version', 1, '1')")

	require.Error(t, err)
}

func TestMetadata_VersionIsRequired(t *testing.T) {
	t.Parallel()

	db := openMemory(t)
	exec(t, db, Metadata)

	_, err := db.ExecContext(t.Context(), "INSERT INTO metadata (field, value) VALUES ('new_field', 'x')")

	require.Error(t, err)
}

func TestBlocks_PrimaryKeyIsKeyspaceAndName(t *testing.T) {
	t.Parallel()

	db := openMemory(t)
	exec(t, db, Blocks)

	insert := "INSERT INTO blocks (keyspace, name, keyspace_path, checksum, count, expiring_count, low, high) VALUES (?, ?, 'p', 'c', 1, 0, 'a', 'b')"
	exec(t, db, insert, "ks1", "block1")
	exec(t, db, insert, "ks2", "block1")
	exec(t, db, insert, "ks1", "block2")

	_, err := db.ExecContext(t.Context(), insert, "ks1", "block1")
	require.Error(t, err)
	require.Equal(t, 3, count(t, db, "SELECT COUNT(*) FROM blocks"))
}

func TestBlocks_IndexChecksumIsOptional(t *testing.T) {
	t.Parallel()

	db := openMemory(t)
	exec(t, db, Blocks)

	exec(t, db, "INSERT INTO blocks (keyspace, name, keyspace_path, checksum, count, expiring_count, low, high) VALUES ('k', 'n', 'p', 'c', 1, 0, 'a', 'b')")

	require.Equal(t, 1, count(t, db, "SELECT COUNT(*) FROM blocks WHERE index_checksum IS NULL"))
}

func TestBlocks_RequiredColumns(t *testing.T) {
	t.Parallel()

	db := openMemory(t)
	exec(t, db, Blocks)

	for name, insert := range map[string]string{
		"keyspace":       "INSERT INTO blocks (name, keyspace_path, checksum, count, expiring_count, low, high) VALUES ('n', 'p', 'c', 1, 0, 'a', 'b')",
		"name":           "INSERT INTO blocks (keyspace, keyspace_path, checksum, count, expiring_count, low, high) VALUES ('k', 'p', 'c', 1, 0, 'a', 'b')",
		"keyspace_path":  "INSERT INTO blocks (keyspace, name, checksum, count, expiring_count, low, high) VALUES ('k', 'n', 'c', 1, 0, 'a', 'b')",
		"checksum":       "INSERT INTO blocks (keyspace, name, keyspace_path, count, expiring_count, low, high) VALUES ('k', 'n', 'p', 1, 0, 'a', 'b')",
		"count":          "INSERT INTO blocks (keyspace, name, keyspace_path, checksum, expiring_count, low, high) VALUES ('k', 'n', 'p', 'c', 0, 'a', 'b')",
		"expiring_count": "INSERT INTO blocks (keyspace, name, keyspace_path, checksum, count, low, high) VALUES ('k', 'n', 'p', 'c', 1, 'a', 'b')",
		"low":            "INSERT INTO blocks (keyspace, name, keyspace_path, checksum, count, expiring_count, high) VALUES ('k', 'n', 'p', 'c', 1, 0, 'b')",
		"high":           "INSERT INTO blocks (keyspace, name, keyspace_path, checksum, count, expiring_count, low) VALUES ('k', 'n', 'p', 'c', 1, 0, 'a')",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := db.ExecContext(t.Context(), insert)
			require.Error(t, err)
		})
	}
}

func TestKVs_UniqueOnKeyspaceKeyVersion(t *testing.T) {
	t.Parallel()

	db := openMemory(t)
	exec(t, db, KVs)

	insert := "INSERT INTO kvs (keyspace, key, value, is_deleted, version, compression) VALUES (?, ?, x'7b7d', 0, ?, 0)"
	exec(t, db, insert, "ks", "k", 1)
	exec(t, db, insert, "ks", "k", 2)
	exec(t, db, insert, "ks", "other", 1)
	exec(t, db, insert, "other", "k", 1)

	_, err := db.ExecContext(t.Context(), insert, "ks", "k", 1)

	require.Error(t, err)
	require.Equal(t, 4, count(t, db, "SELECT COUNT(*) FROM kvs"))
}

func TestKVs_IndexServesNewestVersionFirst(t *testing.T) {
	t.Parallel()

	db := openMemory(t)
	exec(t, db, KVs)
	for v := 1; v <= 3; v++ {
		exec(t, db, "INSERT INTO kvs (keyspace, key, is_deleted, version, compression) VALUES ('ks', 'k', 0, ?, 0)", v)
	}

	var version int
	require.NoError(t, db.QueryRowContext(t.Context(),
		"SELECT version FROM kvs WHERE keyspace = 'ks' AND key = 'k' ORDER BY version DESC LIMIT 1").Scan(&version))
	require.Equal(t, 3, version)

	var plan string
	rows, err := db.QueryContext(t.Context(),
		"EXPLAIN QUERY PLAN SELECT version FROM kvs WHERE keyspace = 'ks' AND key = 'k' ORDER BY version DESC LIMIT 1")
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &notUsed, &detail))
		plan += detail + "\n"
	}
	require.NoError(t, rows.Err())
	require.Contains(t, plan, "idx_kvs_keyspace_key_version")
}

func TestKVs_RequiredAndOptionalColumns(t *testing.T) {
	t.Parallel()

	db := openMemory(t)
	exec(t, db, KVs)

	// value, expires_at and metadata are optional
	exec(t, db, "INSERT INTO kvs (keyspace, key, is_deleted, version, compression) VALUES ('k', 'a', 1, 1, 0)")

	for name, insert := range map[string]string{
		"keyspace":    "INSERT INTO kvs (key, is_deleted, version, compression) VALUES ('a', 0, 1, 0)",
		"key":         "INSERT INTO kvs (keyspace, is_deleted, version, compression) VALUES ('k', 0, 1, 0)",
		"is_deleted":  "INSERT INTO kvs (keyspace, key, version, compression) VALUES ('k', 'a', 1, 0)",
		"version":     "INSERT INTO kvs (keyspace, key, is_deleted, compression) VALUES ('k', 'a', 0, 0)",
		"compression": "INSERT INTO kvs (keyspace, key, is_deleted, version) VALUES ('k', 'a', 0, 1)",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := db.ExecContext(t.Context(), insert)
			require.Error(t, err)
		})
	}
}

func TestWriteTimestamps_VersionIsPrimaryKey(t *testing.T) {
	t.Parallel()

	db := openMemory(t)
	exec(t, db, WriteTimestamps)

	exec(t, db, "INSERT INTO write_timestamps (version, value) VALUES ('1', '2025-01-01T00:00:00Z')")

	_, err := db.ExecContext(t.Context(), "INSERT INTO write_timestamps (version, value) VALUES ('1', '2025-01-02T00:00:00Z')")
	require.Error(t, err)

	_, err = db.ExecContext(t.Context(), "INSERT INTO write_timestamps (version) VALUES ('2')")
	require.Error(t, err, "value is required")
}
