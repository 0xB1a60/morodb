// Package cksumvfs adds SQLite's checksum VFS shim to an UNMODIFIED
// github.com/mattn/go-sqlite3. It compiles SQLite's ext/misc/cksumvfs.c
// (public domain) in this package; the symbols it needs resolve at link time
// against the SQLite that mattn already bundles.
//
// Import it for its side effect (or call Register) BEFORE opening databases:
//
//	import _ "github.com/0xB1a60/morodb/pkg/cksumvfs"
package cksumvfs

/*
extern int sqlite3_register_cksumvfs(const char *NotUsed);
*/
import "C"

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"sync"

	_ "github.com/mattn/go-sqlite3"
)

var register = sync.OnceValue(func() error {
	if rc := C.sqlite3_register_cksumvfs(nil); rc != 0 {
		return fmt.Errorf("cksumvfs: register failed (rc=%d)", int(rc))
	}
	return nil
})

// Register registers "cksmvfs" as the default VFS and adds the
// checksum_verification pragma and cksum_init() function to new connections.
// It registers only once, every call returns the result of the first one.
func Register() error {
	return register()
}

func init() {
	if err := Register(); err != nil {
		panic(err)
	}
}

// Enable turns on 8-byte page checksums for the main database. It is a no-op
// if they are already active. For WAL databases, close and reopen all
// connections afterwards.
func Enable(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquiring connection: %w", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			slog.ErrorContext(ctx, "err closing connection",
				"err", closeErr)
		}
	}()

	var on int
	err = conn.QueryRowContext(ctx, `PRAGMA main.checksum_verification`).Scan(&on)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			log.Panic("BUG: cksumvfs: not active (was Register called before opening the connection?)")
		}
		return fmt.Errorf("checksum_verification: %w", err)
	}

	if on == 1 {
		return nil
	}

	if _, err = conn.ExecContext(ctx, `SELECT cksum_init('main')`); err != nil {
		return fmt.Errorf("cksum_init: %w", err)
	}
	if _, err = conn.ExecContext(ctx, `VACUUM`); err != nil {
		return fmt.Errorf("vacuuming: %w", err)
	}
	return nil
}
