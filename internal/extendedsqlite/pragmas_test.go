package extendedsqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPragmas_Default(t *testing.T) {
	t.Parallel()

	require.Equal(t, "PRAGMA mmap_size=0; PRAGMA page_size=4096", Pragmas().Build())
}

func TestPragmas_ReplayLog(t *testing.T) {
	t.Parallel()

	got := Pragmas().ReplayLog().Build()

	require.Equal(t,
		"PRAGMA mmap_size=0; PRAGMA page_size=4096; PRAGMA wal_autocheckpoint=0; PRAGMA checksum_verification=OFF", got)
}

func TestPragmas_ReturnsSameBuilder(t *testing.T) {
	t.Parallel()

	b := Pragmas()

	require.Same(t, b, b.ReplayLog())
}

func TestPragmas_BuildersAreIndependent(t *testing.T) {
	t.Parallel()

	withReplay := Pragmas().ReplayLog()
	plain := Pragmas()

	require.NotContains(t, plain.Build(), "wal_autocheckpoint")
	require.Contains(t, withReplay.Build(), "wal_autocheckpoint")
}

func TestPragmas_BuildIsRepeatable(t *testing.T) {
	t.Parallel()

	b := Pragmas().ReplayLog()

	first := b.Build()
	second := b.Build()
	require.Equal(t, first, second)
}

func TestPragmas_EveryEntryIsAPragmaStatement(t *testing.T) {
	t.Parallel()

	got := Pragmas().ReplayLog().Build()

	require.Equal(t, 4, countOccurrences(got, "PRAGMA "))
	require.NotContains(t, got, ";;")
	require.NotEqual(t, ';', rune(got[len(got)-1]), "no trailing separator")
}

func countOccurrences(s, sub string) int {
	n := 0
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			n++
		}
	}
	return n
}

func TestPragmas_AreAcceptedBySQLite(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "pragmas.db")
	db, err := sql.Open("sqlite3", ConnectionParameters(path).Replay().Build())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)

	// the page size has to be set before the database file is initialised
	_, err = db.ExecContext(context.Background(), Pragmas().ReplayLog().Build())
	require.NoError(t, err)

	_, err = db.ExecContext(context.Background(), "CREATE TABLE t (id INTEGER)")
	require.NoError(t, err)

	var pageSize, autoCheckpoint, mmap int
	require.NoError(t, db.QueryRowContext(t.Context(), "PRAGMA page_size").Scan(&pageSize))
	require.NoError(t, db.QueryRowContext(t.Context(), "PRAGMA wal_autocheckpoint").Scan(&autoCheckpoint))
	require.NoError(t, db.QueryRowContext(t.Context(), "PRAGMA mmap_size").Scan(&mmap))

	require.Equal(t, 4096, pageSize)
	require.Equal(t, 0, autoCheckpoint)
	require.Equal(t, 0, mmap)
}
