package cksumvfs

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Benchmarks comparing a plain SQLite database against one using the checksum
// VFS with verify-on-read disabled (checksums are still computed on every
// write; only the read-side verification is turned off, once, after open).
//
//	go test -run '^$' -bench . -benchmem ./pkg/cksumvfs/
//
// Both variants use identical settings (WAL, synchronous=NORMAL, one pooled
// connection, small page cache) so the only difference is the VFS shim and the
// 8 reserved checksum bytes per page. The "normal" variant opens the file with
// vfs=unix, i.e. it bypasses the cksm shim entirely: because cksumvfs registers
// itself as the process-wide default VFS, a plain open would otherwise still go
// through the shim (just without checksums).

var (
	benchRowCounts = []int{1, 100, 1000, 10_000}

	benchVariants = []struct {
		name  string
		cksum bool
	}{
		{"normal", false},
		{"cksum", true},
	}
)

const (
	benchPayloadSize = 256
	// Rows to keep in play before insert/delete benchmarks recycle the table.
	benchPoolRows = 50_000
)

var benchPayload = func() []byte {
	p := make([]byte, benchPayloadSize)
	for i := range p {
		p[i] = byte(i * 7)
	}
	return p
}()

// setupBenchDB creates a database file with an empty table, optionally enables
// checksums, and returns a single-connection handle ready for benchmarking.
func setupBenchDB(b *testing.B, cksum bool) *sql.DB {
	b.Helper()
	ctx := context.Background()
	path := filepath.Join(b.TempDir(), "bench.db")

	// The plain database must bypass the (default) checksum VFS entirely.
	vfs := ""
	if !cksum {
		vfs = "&vfs=unix"
	}

	// Phase 1: create the schema (and enable checksums) in rollback-journal mode.
	setup, err := sql.Open("sqlite3", "file:"+path+"?_journal_mode=DELETE"+vfs)
	require.NoError(b, err)
	_, err = setup.ExecContext(ctx, `CREATE TABLE t (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		payload BLOB NOT NULL
	)`)
	require.NoError(b, err)
	if cksum {
		require.NoError(b, Enable(ctx, setup))
	}
	require.NoError(b, setup.Close())

	// Guard against silently benchmarking the wrong thing.
	wantReserve := byte(0)
	if cksum {
		wantReserve = 8
	}
	require.Equal(b, wantReserve, reserveBytes(b, path), "reserve bytes (cksum=%v)", cksum)

	// Phase 2: reopen for benchmarking.
	db, err := sql.Open("sqlite3", "file:"+path+"?_journal_mode=WAL&_synchronous=NORMAL"+vfs)
	require.NoError(b, err)
	b.Cleanup(func() { _ = db.Close() })

	// One connection for the lifetime of the benchmark: the verification
	// pragma is per-connection state, and this keeps both variants identical.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)

	// A small page cache forces larger tables to go through the VFS instead of
	// being served entirely from SQLite's in-memory cache.
	const benchCacheKiB = 64
	_, err = db.ExecContext(ctx, fmt.Sprintf(`PRAGMA cache_size=-%d`, benchCacheKiB))
	require.NoError(b, err)

	if cksum {
		// Read page 1 first: the VFS re-derives its flags whenever page 1 is
		// read, so the pragma must come after that initial read.
		var n int
		require.NoError(b, db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master`).Scan(&n))
		_, err = db.ExecContext(ctx, `PRAGMA checksum_verification=OFF`)
		require.NoError(b, err)
		require.Equal(b, 0, checksumPragma(b, ctx, db), "verification should be off")
	}
	return db
}

// insertRows inserts count rows in a single transaction, with explicit ids
// [from, from+count) or auto-assigned ids.
func insertRows(b *testing.B, db *sql.DB, from, count int, explicitID bool) {
	b.Helper()
	ctx := context.Background()

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(b, err)
	defer func() { _ = tx.Rollback() }() // no-op after Commit

	stmt, err := tx.PrepareContext(ctx, `INSERT INTO t (id, name, payload) VALUES (?, ?, ?)`)
	require.NoError(b, err)
	for i := range count {
		var id any
		if explicitID {
			id = int64(from + i)
		}
		_, err := stmt.ExecContext(ctx, id, "name", benchPayload)
		require.NoError(b, err)
	}
	require.NoError(b, stmt.Close())
	require.NoError(b, tx.Commit())
}

// runMatrix runs fn for every (row count, variant) pair. Sub-benchmark names
// look like "rows=100/cksum".
func runMatrix(b *testing.B, fn func(b *testing.B, db *sql.DB, rows int)) {
	for _, rows := range benchRowCounts {
		for _, v := range benchVariants {
			b.Run(fmt.Sprintf("rows=%d/%s", rows, v.name), func(b *testing.B) {
				db := setupBenchDB(b, v.cksum)
				b.ReportAllocs()
				fn(b, db, rows)
				if b.N > 0 {
					b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*rows), "ns/row")
				}
				if v.cksum {
					// Make sure nothing re-enabled verification mid-run.
					require.Equal(b, 0, checksumPragma(b, context.Background(), db),
						"verification was re-enabled during the benchmark")
				}
			})
		}
	}
}

func BenchmarkSelect(b *testing.B) {
	runMatrix(b, func(b *testing.B, db *sql.DB, rows int) {
		ctx := context.Background()
		insertRows(b, db, 1, rows, true)

		b.ResetTimer()
		for range b.N {
			r, err := db.QueryContext(ctx, `SELECT id, name, payload FROM t`)
			require.NoError(b, err)

			n := 0
			for r.Next() {
				var (
					id            int64
					name, payload sql.RawBytes
				)
				if err := r.Scan(&id, &name, &payload); err != nil {
					_ = r.Close()
					require.NoError(b, err)
				}
				n++
			}
			err = r.Err()
			_ = r.Close()
			require.NoError(b, err)
			require.Equal(b, rows, n)
		}
	})
}

func BenchmarkInsert(b *testing.B) {
	runMatrix(b, func(b *testing.B, db *sql.DB, rows int) {
		ctx := context.Background()
		inserted := 0

		b.ResetTimer()
		for range b.N {
			insertRows(b, db, 0, rows, false)
			inserted += rows

			// Recycle the table now and then so it doesn't grow without bound
			// (freed pages are reused, so the file size stays flat).
			if inserted >= benchPoolRows {
				b.StopTimer()
				_, err := db.ExecContext(ctx, `DELETE FROM t`)
				require.NoError(b, err)
				inserted = 0
				b.StartTimer()
			}
		}
	})
}

func BenchmarkDelete(b *testing.B) {
	runMatrix(b, func(b *testing.B, db *sql.DB, rows int) {
		ctx := context.Background()

		// A pool that is a whole multiple of `rows`, at least benchPoolRows big.
		pool := rows * ((benchPoolRows + rows - 1) / rows)
		cursor := pool // forces a refill on the first iteration

		stmt, err := db.PrepareContext(ctx, `DELETE FROM t WHERE id >= ? AND id < ?`)
		require.NoError(b, err)
		defer func() {
			require.NoError(b, stmt.Close())
		}()

		b.ResetTimer()
		for range b.N {
			if cursor >= pool {
				b.StopTimer()
				insertRows(b, db, 1, pool, true)
				cursor = 0
				b.StartTimer()
			}
			res, err := stmt.ExecContext(ctx, cursor+1, cursor+1+rows)
			require.NoError(b, err)
			affected, err := res.RowsAffected()
			require.NoError(b, err)
			require.EqualValues(b, rows, affected)
			cursor += rows
		}
	})
}
