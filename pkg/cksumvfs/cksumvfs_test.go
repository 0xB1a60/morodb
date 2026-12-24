package cksumvfs

import (
	"context"
	"database/sql"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// openDB opens a file-backed database. The checksum VFS needs a real file, so
// :memory: is not an option.
func openDB(t testing.TB, path, params string) *sql.DB {
	t.Helper()
	dsn := "file:" + path
	if params != "" {
		dsn += "?" + params
	}
	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newDBPath(t testing.TB) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "test.db")
}

func checksumPragma(t testing.TB, ctx context.Context, q rowQuerier) int {
	t.Helper()
	var v int
	require.NoError(t, q.QueryRowContext(ctx, `PRAGMA main.checksum_verification`).Scan(&v))
	return v
}

func readHeader(t testing.TB, path string) []byte {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, f.Close())
	}()

	hdr := make([]byte, 100)
	_, err = f.ReadAt(hdr, 0)
	require.NoError(t, err)
	return hdr
}

func reserveBytes(t testing.TB, path string) byte {
	t.Helper()
	const headerReserveOffset = 20 // "bytes of unused space at end of each page"
	return readHeader(t, path)[headerReserveOffset]
}

func pageSize(t testing.TB, path string) int {
	t.Helper()
	const headerPageSizeOffset = 16
	ps := int(binary.BigEndian.Uint16(readHeader(t, path)[headerPageSizeOffset:]))
	if ps == 1 {
		return 65536
	}
	return ps
}

func seed(t testing.TB, ctx context.Context, db *sql.DB, n int) {
	t.Helper()
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS t (id INTEGER PRIMARY KEY, b BLOB)`)
	require.NoError(t, err)

	payload := make([]byte, 200)
	for i := range payload {
		payload[i] = byte(i)
	}
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	for range n {
		_, err := tx.ExecContext(ctx, `INSERT INTO t (b) VALUES (?)`, payload)
		if err != nil {
			_ = tx.Rollback()
		}
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit())
}

func count(t testing.TB, ctx context.Context, db *sql.DB) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM t`).Scan(&n))
	return n
}

func TestRegister_Idempotent(t *testing.T) {
	t.Parallel()

	for i := range 3 {
		require.NoError(t, Register(), "Register call %d", i)
	}
}

func TestVFSActiveOnFreshDatabase(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := newDBPath(t)
	db := openDB(t, path, "")
	seed(t, ctx, db, 1)

	// The pragma is only answered by the cksm VFS; with no VFS it would
	// return no rows. A database without checksums reports 0.
	require.Equal(t, 0, checksumPragma(t, ctx, db))
	require.EqualValues(t, 0, reserveBytes(t, path))
}

func TestEnable_SetsReserveBytesAndVerification(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := newDBPath(t)
	db := openDB(t, path, "")
	seed(t, ctx, db, 500)

	require.NoError(t, Enable(ctx, db))

	require.EqualValues(t, 8, reserveBytes(t, path))
	require.Equal(t, 1, checksumPragma(t, ctx, db))
	// Data must survive the VACUUM.
	require.Equal(t, 500, count(t, ctx, db))
}

func TestEnable_Idempotent(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := newDBPath(t)
	db := openDB(t, path, "")
	seed(t, ctx, db, 50)

	for i := range 3 {
		require.NoError(t, Enable(ctx, db), "Enable call %d", i)
	}
	require.EqualValues(t, 8, reserveBytes(t, path))
	require.Equal(t, 50, count(t, ctx, db))
}

func TestEnable_CanceledContext(t *testing.T) {
	t.Parallel()

	db := openDB(t, newDBPath(t), "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	require.ErrorIs(t, Enable(ctx, db), context.Canceled)
}

func TestEnable_ClosedDB(t *testing.T) {
	t.Parallel()

	db := openDB(t, newDBPath(t), "")
	require.NoError(t, db.Close())

	require.Error(t, Enable(context.Background(), db))
}

func TestPersistsAcrossReopen(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := newDBPath(t)

	db := openDB(t, path, "")
	seed(t, ctx, db, 300)
	require.NoError(t, Enable(ctx, db))
	// Writes after enabling must also carry checksums and be readable.
	seed(t, ctx, db, 100)
	require.NoError(t, db.Close())

	db2 := openDB(t, path, "")
	require.Equal(t, 1, checksumPragma(t, ctx, db2))
	require.Equal(t, 400, count(t, ctx, db2))

	var res string
	require.NoError(t, db2.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res))
	require.Equal(t, "ok", res)
}

func TestVerificationCanBeToggled(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := newDBPath(t)
	db := openDB(t, path, "")
	seed(t, ctx, db, 10)
	require.NoError(t, Enable(ctx, db))

	// The pragma is per-connection state, so pin one connection.
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, conn.Close())
	}()

	require.Equal(t, 1, checksumPragma(t, ctx, conn))

	_, err = conn.ExecContext(ctx, `PRAGMA checksum_verification=OFF`)
	require.NoError(t, err)
	require.Equal(t, 0, checksumPragma(t, ctx, conn))

	_, err = conn.ExecContext(ctx, `PRAGMA checksum_verification=ON`)
	require.NoError(t, err)
	require.Equal(t, 1, checksumPragma(t, ctx, conn))
}

func TestPageSizeChangeIgnoredOnChecksumDB(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := newDBPath(t)
	db := openDB(t, path, "")
	seed(t, ctx, db, 100)
	require.NoError(t, Enable(ctx, db))
	before := pageSize(t, path)

	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, conn.Close())
	}()

	// The VFS swallows page_size changes on checksum databases.
	_, _ = conn.ExecContext(ctx, `PRAGMA page_size=1024`)
	_, err = conn.ExecContext(ctx, `VACUUM`)
	require.NoError(t, err)

	require.Equal(t, before, pageSize(t, path))
	require.EqualValues(t, 8, reserveBytes(t, path))
}

// corrupt flips one byte in the given page (1-based) of the database file.
func corrupt(t testing.TB, path string, page, offsetInPage int) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, f.Close())
	}()

	off := int64((page-1)*pageSize(t, path) + offsetInPage)
	b := make([]byte, 1)
	_, err = f.ReadAt(b, off)
	require.NoError(t, err)
	b[0] ^= 0xFF
	_, err = f.WriteAt(b, off)
	require.NoError(t, err)
	require.NoError(t, f.Sync())
}

func TestCorruptionIsDetected(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := newDBPath(t)

	db := openDB(t, path, "")
	seed(t, ctx, db, 1000) // ~200KB, many pages
	require.NoError(t, Enable(ctx, db))
	require.NoError(t, db.Close())

	// Damage a byte in the body of page 3 (a data page, not the header page).
	corrupt(t, path, 3, 300)

	db2 := openDB(t, path, "")
	var n int
	err := db2.QueryRowContext(ctx, `SELECT sum(length(b)) FROM t`).Scan(&n)
	require.Error(t, err, "full scan of corrupted db should fail")

	var se sqlite3.Error
	require.ErrorAs(t, err, &se)
	require.Equal(t, sqlite3.ErrIoErr, se.Code)
	const sqliteIOErrData = 10 | (32 << 8) // SQLITE_IOERR_DATA
	require.EqualValues(t, sqliteIOErrData, se.ExtendedCode)
}

func TestCorruptionIgnoredWhenVerificationOff(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := newDBPath(t)

	db := openDB(t, path, "")
	seed(t, ctx, db, 1000)
	require.NoError(t, Enable(ctx, db))
	require.NoError(t, db.Close())

	// Corrupt the last byte of page 3 (inside the checksum itself) so only
	// the checksum, not the b-tree structure, is wrong.
	corrupt(t, path, 3, pageSize(t, path)-1)

	db2 := openDB(t, path, "")
	conn, err := db2.Conn(ctx)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, conn.Close())
	}()

	var n int
	require.Error(t, conn.QueryRowContext(ctx, `SELECT sum(length(b)) FROM t`).Scan(&n),
		"scan should fail with verification on")

	_, err = conn.ExecContext(ctx, `PRAGMA checksum_verification=OFF`)
	require.NoError(t, err)
	require.NoError(t, conn.QueryRowContext(ctx, `SELECT count(*) FROM t`).Scan(&n))
	require.Equal(t, 1000, n)
}

func TestEnable_WAL(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := newDBPath(t)

	db := openDB(t, path, "_journal_mode=WAL")
	seed(t, ctx, db, 300)
	require.NoError(t, Enable(ctx, db))
	// As documented, WAL databases need all connections closed and reopened.
	require.NoError(t, db.Close())

	db2 := openDB(t, path, "_journal_mode=WAL")
	require.Equal(t, 1, checksumPragma(t, ctx, db2))
	require.Equal(t, 300, count(t, ctx, db2))

	seed(t, ctx, db2, 50)
	require.Equal(t, 350, count(t, ctx, db2))
}

func TestEnable_NewConnectionsOfSamePoolSeeVerification(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := newDBPath(t)
	db := openDB(t, path, "")
	seed(t, ctx, db, 10)

	require.NoError(t, Enable(ctx, db))

	// two connections held at once, so the pool has to open a second one
	c1, err := db.Conn(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, c1.Close()) }()

	c2, err := db.Conn(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, c2.Close()) }()

	require.Equal(t, 1, checksumPragma(t, ctx, c1))
	require.Equal(t, 1, checksumPragma(t, ctx, c2))
}

func TestEnable_KeepsExistingData(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	db := openDB(t, newDBPath(t), "")
	seed(t, ctx, db, 250)

	require.NoError(t, Enable(ctx, db))

	require.Equal(t, 250, count(t, ctx, db))
}

func TestEnable_OnEmptyDatabase(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := newDBPath(t)
	db := openDB(t, path, "")

	require.NoError(t, Enable(ctx, db))

	require.Equal(t, 1, checksumPragma(t, ctx, db))
}

func TestEnable_FailsWhenDatabaseHasOpenTransaction(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	db := openDB(t, newDBPath(t), "")
	seed(t, ctx, db, 1)
	db.SetMaxOpenConns(1)

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()

	// the pool is exhausted by the transaction, a canceled context must surface as an error
	cctx, cancel := context.WithCancel(ctx)
	cancel()

	err = Enable(cctx, db)
	require.Error(t, err)
}

func TestEnable_PanicsWhenVFSIsNotActive(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	// explicitly selecting a different vfs bypasses the checksum vfs
	defaultVFS := "unix"
	if runtime.GOOS == "windows" {
		defaultVFS = "win32"
	}
	db := openDB(t, newDBPath(t), "vfs="+defaultVFS)
	seed(t, ctx, db, 1)

	require.Panics(t, func() {
		_ = Enable(ctx, db)
	})
}

func TestEnable_ConcurrentCallsAreSafe(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := newDBPath(t)
	db := openDB(t, path, "")
	seed(t, ctx, db, 5)

	errs := make(chan error, 4)
	for range 4 {
		go func() { errs <- Enable(ctx, db) }()
	}

	for range 4 {
		// SQLite may report a busy database for concurrent VACUUMs, but nothing may panic
		if err := <-errs; err != nil {
			t.Logf("concurrent enable: %v", err)
		}
	}

	require.Equal(t, 1, checksumPragma(t, ctx, db))
	require.Equal(t, 5, count(t, ctx, db))
}

func TestRegister_ReturnsSameResultEveryTime(t *testing.T) {
	t.Parallel()

	first := Register()
	second := Register()

	require.Equal(t, first, second)
	require.NoError(t, first)
}

func TestEnable_ReadOnlyDatabaseFailsWithoutChangingFile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := newDBPath(t)
	seed(t, ctx, openDB(t, path, ""), 3)
	before := reserveBytes(t, path)

	ro := openDB(t, path, "mode=ro")
	err := Enable(ctx, ro)
	require.Error(t, err)
	require.Contains(t, err.Error(), "vacuum")

	require.Equal(t, before, reserveBytes(t, path))
	require.Equal(t, 3, count(t, ctx, ro))
}
