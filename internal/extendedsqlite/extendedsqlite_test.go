package extendedsqlite

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIntegrityCheckOk(t *testing.T) {
	t.Parallel()

	require.Equal(t, "ok", IntegrityCheckOk)
}

func TestIntegrityCheckOk_MatchesSQLiteIntegrityCheckResult(t *testing.T) {
	t.Parallel()

	db := openWith(t, ConnectionParameters(filepath.Join(t.TempDir(), "i.db")).Write().Build())
	_, err := db.ExecContext(t.Context(), "CREATE TABLE t (id INTEGER)")
	require.NoError(t, err)

	require.Equal(t, IntegrityCheckOk, queryString(t, db, "PRAGMA integrity_check"))
}

func TestExecuteFromAttachedDatabase_Format(t *testing.T) {
	t.Parallel()

	got := ExecuteFromAttachedDatabase("/data/x.db", "SELECT 1;")

	require.Equal(t, "ATTACH 'file:/data/x.db' AS other;\n\nSELECT 1;\n\nDETACH other;", got)
}

func TestExecuteFromAttachedDatabase_KeepsStatementVerbatim(t *testing.T) {
	t.Parallel()

	sqlText := "INSERT INTO a SELECT * FROM other.b WHERE x = ?"

	require.Contains(t, ExecuteFromAttachedDatabase("p", sqlText), "\n\n"+sqlText+"\n\n")
}

func newSourceDB(t *testing.T, rows int) string {
	t.Helper()

	return newSourceDBIn(t, t.TempDir(), "source.db", rows)
}

func newSourceDBIn(t *testing.T, dir, name string, rows int) string {
	t.Helper()

	require.NoError(t, os.MkdirAll(dir, 0o755))

	path := filepath.Join(dir, name)
	db := openWith(t, ConnectionParameters(path).Write().Build())
	_, err := db.ExecContext(t.Context(), "CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT)")
	require.NoError(t, err)
	for i := range rows {
		_, err = db.ExecContext(t.Context(), "INSERT INTO t (name) VALUES (?)", fmt.Sprintf("row-%d", i))
		require.NoError(t, err)
	}
	require.NoError(t, db.Close())
	return path
}

func TestExecuteFromAttachedDatabase_CopiesDataAndDetaches(t *testing.T) {
	t.Parallel()

	source := newSourceDB(t, 5)
	target := openWith(t, ConnectionParameters(filepath.Join(t.TempDir(), "target.db")).Write().Build())
	_, err := target.ExecContext(t.Context(), "CREATE TABLE copy (id INTEGER, name TEXT)")
	require.NoError(t, err)

	_, err = target.ExecContext(context.Background(),
		ExecuteFromAttachedDatabase(source, "INSERT INTO copy SELECT id, name FROM other.t;"))
	require.NoError(t, err)

	require.Equal(t, "5", queryString(t, target, "SELECT COUNT(*) FROM copy"))

	// single connection pool: the attached database must be gone again
	require.Equal(t, "1", queryString(t, target, "SELECT COUNT(*) FROM pragma_database_list"))
}

func TestExecuteFromAttachedDatabase_SupportsBoundParameters(t *testing.T) {
	t.Parallel()

	source := newSourceDB(t, 5)
	target := openWith(t, ConnectionParameters(filepath.Join(t.TempDir(), "target.db")).Write().Build())
	_, err := target.ExecContext(t.Context(), "CREATE TABLE copy (id INTEGER, name TEXT)")
	require.NoError(t, err)

	_, err = target.ExecContext(context.Background(),
		ExecuteFromAttachedDatabase(source, "INSERT INTO copy SELECT id, name FROM other.t WHERE name = ?;"), "row-3")
	require.NoError(t, err)

	require.Equal(t, "row-3", queryString(t, target, "SELECT name FROM copy"))
}

func TestExecuteFromAttachedDatabase_MissingStatementTargetFails(t *testing.T) {
	t.Parallel()

	source := newSourceDB(t, 1)
	target := openWith(t, ConnectionParameters(filepath.Join(t.TempDir(), "target.db")).Write().Build())

	_, err := target.ExecContext(context.Background(),
		ExecuteFromAttachedDatabase(source, "INSERT INTO does_not_exist SELECT * FROM other.t;"))

	require.Error(t, err)
}

func TestExecuteFromAttachedDatabase_SchemaIsAliasedAsOther(t *testing.T) {
	t.Parallel()

	source := newSourceDB(t, 3)
	target := openWith(t, ConnectionParameters(filepath.Join(t.TempDir(), "target.db")).Write().Build())
	_, err := target.ExecContext(t.Context(), "CREATE TABLE count_holder (n INTEGER)")
	require.NoError(t, err)

	_, err = target.ExecContext(context.Background(),
		ExecuteFromAttachedDatabase(source, "INSERT INTO count_holder SELECT COUNT(*) FROM other.t;"))
	require.NoError(t, err)

	require.Equal(t, "3", queryString(t, target, "SELECT n FROM count_holder"))
}

func TestExecuteFromAttachedDatabase_PathWithSpaces(t *testing.T) {
	t.Parallel()

	source := newSourceDBIn(t, filepath.Join(t.TempDir(), "dir with spaces"), "source db.db", 2)
	target := openWith(t, ConnectionParameters(filepath.Join(t.TempDir(), "target.db")).Write().Build())
	_, err := target.ExecContext(t.Context(), "CREATE TABLE copy (id INTEGER, name TEXT)")
	require.NoError(t, err)

	_, err = target.ExecContext(context.Background(),
		ExecuteFromAttachedDatabase(source, "INSERT INTO copy SELECT id, name FROM other.t;"))
	require.NoError(t, err)

	require.Equal(t, "2", queryString(t, target, "SELECT COUNT(*) FROM copy"))
}

// The path must never be able to inject additional statements.
func TestExecuteFromAttachedDatabase_PathCannotInjectSQL(t *testing.T) {
	t.Parallel()

	target := openWith(t, ConnectionParameters(filepath.Join(t.TempDir(), "target.db")).Write().Build())
	_, err := target.ExecContext(t.Context(), "CREATE TABLE victim (id INTEGER)")
	require.NoError(t, err)

	_, _ = target.ExecContext(context.Background(),
		ExecuteFromAttachedDatabase(filepath.Join(t.TempDir(), "x'; DROP TABLE victim; --"), "SELECT 1;"))

	var n int
	require.NoError(t, target.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM sqlite_master WHERE name = 'victim'").Scan(&n))
	require.Equal(t, 1, n, "victim table was dropped through the file path")
}
