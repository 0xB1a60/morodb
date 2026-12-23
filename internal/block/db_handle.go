package block

import (
	"database/sql"
	"log"
	"log/slog"
	"sync/atomic"
)

// evictedBit marks an evicted handle in dbHandle.state, the bits below it count the opens
const evictedBit int64 = 1 << 62

type dbHandle struct {
	db *sql.DB

	getOneStmt *sql.Stmt

	// state holds the evicted flag and the open count in one atomic
	state atomic.Int64

	// onLoaded reports whether the block database is open, for the loaded metric
	onLoaded func(loaded bool)
}

func (d *dbHandle) isEvicted() bool {
	return d.state.Load()&evictedBit != 0
}

func (d *dbHandle) evict() {
	previous := d.state.Or(evictedBit)
	if previous&evictedBit != 0 {
		log.Panic("BUG: evicting database failed: already evicted")
	}

	if previous == 0 {
		d.close()
	}
}

func (d *dbHandle) release() {
	// the last close of an evicted handle
	if d.state.Add(-1) == evictedBit {
		d.close()
	}
}

func (d *dbHandle) close() {
	if err := d.getOneStmt.Close(); err != nil {
		slog.Error("error closing get one statement",
			"err", err)
	}

	if err := d.db.Close(); err != nil {
		slog.Error("error closing database connection",
			"err", err)
	}
	d.onLoaded(false)
}

func (d *dbHandle) tryOpen() (func(), bool) {
	for {
		current := d.state.Load()
		if current&evictedBit != 0 {
			return nil, false
		}

		if d.state.CompareAndSwap(current, current+1) {
			d.onLoaded(true)
			return d.release, true
		}
	}
}
