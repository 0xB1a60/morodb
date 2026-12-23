package extendedsqlite

import (
	"database/sql"
	"fmt"

	"github.com/mattn/go-sqlite3"
)

// ReplayLogDriver is the sql driver of the replay log: it applies the replay log PRAGMAs to every new connection,
// as they are connection settings and a pooled *sql.DB opens connections on demand
const ReplayLogDriver = "sqlite3_replay_log"

func init() {
	pragmas := Pragmas().ReplayLog().Build()

	sql.Register(ReplayLogDriver, &sqlite3.SQLiteDriver{
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			if _, err := conn.Exec(pragmas, nil); err != nil {
				return fmt.Errorf("applying pragmas(%s): %w", pragmas, err)
			}
			return nil
		},
	})
}
