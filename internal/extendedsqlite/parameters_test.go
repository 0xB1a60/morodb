package extendedsqlite

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const baseParameters = "_foreign_keys=false&cache=private&_synchronous=OFF&_recursive_triggers=false&_stmt_cache_size=10"

func splitDSN(t *testing.T, dsn string) (string, []string) {
	t.Helper()

	require.True(t, strings.HasPrefix(dsn, "file:"), dsn)
	path, query, ok := strings.Cut(strings.TrimPrefix(dsn, "file:"), "?")
	require.True(t, ok, dsn)
	return path, strings.Split(query, "&")
}

func TestConnectionParameters_Default(t *testing.T) {
	t.Parallel()

	got := ConnectionParameters("/tmp/db.sqlite").Build()

	require.Equal(t, "file:/tmp/db.sqlite?"+baseParameters+"&_journal_mode=OFF", got)
}

func TestConnectionParameters_Replay(t *testing.T) {
	t.Parallel()

	got := ConnectionParameters("/tmp/db.sqlite").Replay().Build()

	require.Equal(t,
		"file:/tmp/db.sqlite?"+baseParameters+"&_cache_size=-2000&_journal_mode=WAL", got)
}

func TestConnectionParameters_ReadOnly(t *testing.T) {
	t.Parallel()

	got := ConnectionParameters("/tmp/db.sqlite").ReadOnly().Build()

	require.Equal(t,
		"file:/tmp/db.sqlite?"+baseParameters+"&mode=ro&immutable=true&_query_only=true&_auto_vacuum=none&_cache_size=0&_journal_mode=OFF", got)
}

func TestConnectionParameters_Write(t *testing.T) {
	t.Parallel()

	got := ConnectionParameters("/tmp/db.sqlite").Write().Build()

	require.Equal(t,
		"file:/tmp/db.sqlite?"+baseParameters+"&_auto_vacuum=none&_cache_size=0&_journal_mode=OFF", got)
}

func TestConnectionParameters_WriteOnly(t *testing.T) {
	t.Parallel()

	got := ConnectionParameters("/tmp/db.sqlite").WriteOnly().Build()

	require.Equal(t,
		"file:/tmp/db.sqlite?"+baseParameters+"&_auto_vacuum=none&_locking_mode=EXCLUSIVE&_cache_size=0&_journal_mode=OFF", got)
}

func TestConnectionParameters_ReplayUsesWALJournal_OthersDoNot(t *testing.T) {
	t.Parallel()

	for name, dsn := range map[string]string{
		"default":    ConnectionParameters("x").Build(),
		"read only":  ConnectionParameters("x").ReadOnly().Build(),
		"write":      ConnectionParameters("x").Write().Build(),
		"write only": ConnectionParameters("x").WriteOnly().Build(),
	} {
		t.Run(name, func(t *testing.T) {
			require.Contains(t, dsn, "_journal_mode=OFF")
			require.NotContains(t, dsn, "WAL")
		})
	}

	require.Contains(t, ConnectionParameters("x").Replay().Build(), "_journal_mode=WAL")
}

func TestConnectionParameters_BuilderMethodsReturnSameBuilder(t *testing.T) {
	t.Parallel()

	b := ConnectionParameters("x")

	require.Same(t, b, b.Replay())
	require.Same(t, b, b.ReadOnly())
	require.Same(t, b, b.Write())
	require.Same(t, b, b.WriteOnly())
}

func TestConnectionParameters_NoDuplicateKeys(t *testing.T) {
	t.Parallel()

	for name, dsn := range map[string]string{
		"default":    ConnectionParameters("x").Build(),
		"replay":     ConnectionParameters("x").Replay().Build(),
		"read only":  ConnectionParameters("x").ReadOnly().Build(),
		"write":      ConnectionParameters("x").Write().Build(),
		"write only": ConnectionParameters("x").WriteOnly().Build(),
	} {
		t.Run(name, func(t *testing.T) {
			_, params := splitDSN(t, dsn)

			seen := map[string]bool{}
			for _, p := range params {
				key, _, _ := strings.Cut(p, "=")
				require.False(t, seen[key], "duplicate parameter %q in %s", key, dsn)
				seen[key] = true
			}
		})
	}
}

func TestConnectionParameters_IsValidURLQuery(t *testing.T) {
	t.Parallel()

	_, params := splitDSN(t, ConnectionParameters("/tmp/x.db").Replay().IncrementalAutoVacuum().Build())

	values, err := url.ParseQuery(strings.Join(params, "&"))
	require.NoError(t, err)
	require.Equal(t, "WAL", values.Get("_journal_mode"))
	require.Equal(t, "incremental", values.Get("_auto_vacuum"))
}

func TestConnectionParameters_KeepsFilePathUntouched(t *testing.T) {
	t.Parallel()

	path, _ := splitDSN(t, ConnectionParameters("/some/dir/with space/db.sqlite").Build())

	// SQLite decodes the path of a "file:" URI before opening it
	decoded, err := url.PathUnescape(path)
	require.NoError(t, err)
	require.Equal(t, "/some/dir/with space/db.sqlite", decoded)
}

// Build must not change the builder: building twice has to give the same result.
func TestConnectionParameters_BuildIsRepeatable(t *testing.T) {
	t.Parallel()

	b := ConnectionParameters("/tmp/x.db").Write()

	first := b.Build()
	second := b.Build()

	require.Equal(t, first, second)
}

func TestConnectionParameters_BuildersAreIndependent(t *testing.T) {
	t.Parallel()

	a := ConnectionParameters("a").Replay()
	b := ConnectionParameters("b")

	require.NotContains(t, b.Build(), "WAL")
	require.Contains(t, a.Build(), "WAL")
}

func openWith(t *testing.T, dsn string) *sql.DB {
	t.Helper()

	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func queryString(t *testing.T, db *sql.DB, query string) string {
	t.Helper()

	var s string
	require.NoError(t, db.QueryRowContext(context.Background(), query).Scan(&s))
	return s
}

func TestConnectionParameters_ReplayOpensInWALMode(t *testing.T) {
	t.Parallel()

	db := openWith(t, ConnectionParameters(filepath.Join(t.TempDir(), "replay.db")).Replay().IncrementalAutoVacuum().Build())

	require.Equal(t, "wal", queryString(t, db, "PRAGMA journal_mode"))
	require.Equal(t, "2", queryString(t, db, "PRAGMA auto_vacuum"))
	require.Equal(t, "0", queryString(t, db, "PRAGMA synchronous"))
	require.Equal(t, "0", queryString(t, db, "PRAGMA foreign_keys"))
}

func TestConnectionParameters_WriteOpensWithoutJournal(t *testing.T) {
	t.Parallel()

	db := openWith(t, ConnectionParameters(filepath.Join(t.TempDir(), "write.db")).Write().Build())

	require.Equal(t, "off", queryString(t, db, "PRAGMA journal_mode"))
	require.Equal(t, "0", queryString(t, db, "PRAGMA auto_vacuum"))
	require.Equal(t, "0", queryString(t, db, "PRAGMA synchronous"))
}

func TestConnectionParameters_WriteOnlyUsesExclusiveLocking(t *testing.T) {
	t.Parallel()

	db := openWith(t, ConnectionParameters(filepath.Join(t.TempDir(), "wo.db")).WriteOnly().Build())

	require.Equal(t, "exclusive", queryString(t, db, "PRAGMA locking_mode"))
}

func TestConnectionParameters_ReadOnlyRejectsWrites(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "ro.db")
	writer := openWith(t, ConnectionParameters(path).Write().Build())
	_, err := writer.ExecContext(context.Background(), "CREATE TABLE t (id INTEGER); INSERT INTO t VALUES (1)")
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	reader := openWith(t, ConnectionParameters(path).ReadOnly().Build())

	require.Equal(t, "1", queryString(t, reader, "SELECT id FROM t"))

	_, err = reader.ExecContext(context.Background(), "INSERT INTO t VALUES (2)")
	require.Error(t, err)

	_, err = reader.ExecContext(context.Background(), "CREATE TABLE other (id INTEGER)")
	require.Error(t, err)
}
