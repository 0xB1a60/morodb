package block

import (
	"database/sql"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

func TestOnDemandLoader_Remove(t *testing.T) {
	t.Parallel()

	newHandle := func(t *testing.T) *dbHandle {
		t.Helper()

		db, err := sql.Open("sqlite3", ":memory:")
		require.NoError(t, err)
		stmt, err := db.PrepareContext(t.Context(), "SELECT 1")
		require.NoError(t, err)
		return &dbHandle{db: db, getOneStmt: stmt, onLoaded: func(bool) {}}
	}

	load := func(t *testing.T, l *onDemandLoader, path string, handle *dbHandle) {
		t.Helper()

		got, err := l.Get(path, func() (*dbHandle, error) { return handle, nil })
		require.NoError(t, err)
		require.Same(t, handle, got)
	}

	t.Run("closes an unused handle and keeps the others", func(t *testing.T) {
		l := newOnDemandLoader(16)
		removed, kept := newHandle(t), newHandle(t)
		load(t, l, "removed", removed)
		load(t, l, "kept", kept)

		l.Remove("removed")

		require.Error(t, removed.db.PingContext(t.Context()))
		require.NoError(t, kept.db.PingContext(t.Context()))
		l.Purge()
	})

	t.Run("a handle in use is closed by its last reader", func(t *testing.T) {
		l := newOnDemandLoader(16)
		handle := newHandle(t)
		load(t, l, "file", handle)
		release, ok := handle.tryOpen()
		require.True(t, ok)

		l.Remove("file")
		require.NoError(t, handle.db.PingContext(t.Context()))

		release()
		require.Error(t, handle.db.PingContext(t.Context()))
	})

	t.Run("ignores a file that is not loaded", func(t *testing.T) {
		newOnDemandLoader(16).Remove("missing")
	})
}
