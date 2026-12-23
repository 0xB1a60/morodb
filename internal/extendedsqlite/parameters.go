package extendedsqlite

import (
	"fmt"
	"strings"
)

type ConnectionParametersBuilder struct {
	isWal    bool
	filepath string
	values   []string
}

func ConnectionParameters(filepath string) *ConnectionParametersBuilder {
	return &ConnectionParametersBuilder{
		filepath: filepath,
		values: []string{
			"_foreign_keys=false",
			"cache=private",
			// data loss in the event of power-down, crash etc. is not important as everything is already inside object storage and can be rebuilt
			// replay uses checksumvfs + WAL is used to determine that the database is not corrupted
			"_synchronous=OFF",
			"_recursive_triggers=false",
			"_stmt_cache_size=10",
		},
	}
}

func (pcb *ConnectionParametersBuilder) Replay() *ConnectionParametersBuilder {
	pcb.isWal = true
	pcb.values = append(pcb.values,
		// Note: the SQLite cache is invisible in memory dumps, which makes it hard to debug.
		// The 2000-byte size is the bare minimum required for transactions to work.
		"_cache_size=-2000",
	)
	return pcb
}

// IncrementalAutoVacuum is persisted in the database, so it is only needed by the connection that creates it.
// Setting it takes the write lock even when the value does not change, so every new connection setting it
// would wait for the write in progress
func (pcb *ConnectionParametersBuilder) IncrementalAutoVacuum() *ConnectionParametersBuilder {
	pcb.values = append(pcb.values, "_auto_vacuum=incremental")
	return pcb
}

func (pcb *ConnectionParametersBuilder) ReadOnly() *ConnectionParametersBuilder {
	pcb.values = append(pcb.values,
		"mode=ro",
		"immutable=true",
		"_query_only=true",
		"_auto_vacuum=none",
		"_cache_size=0",
	)
	return pcb
}

func (pcb *ConnectionParametersBuilder) Write() *ConnectionParametersBuilder {
	pcb.values = append(pcb.values,
		"_auto_vacuum=none",
		"_cache_size=0",
	)
	return pcb
}

func (pcb *ConnectionParametersBuilder) WriteOnly() *ConnectionParametersBuilder {
	pcb.values = append(pcb.values,
		"_auto_vacuum=none",
		"_locking_mode=EXCLUSIVE",
		"_cache_size=0",
	)
	return pcb
}

func (pcb *ConnectionParametersBuilder) Build() string {
	journalMode := "OFF"
	if pcb.isWal {
		journalMode = "WAL"
	}

	return fmt.Sprintf("%s?%s", FileURI(pcb.filepath),
		strings.Join(append(pcb.values, fmt.Sprintf("_journal_mode=%s", journalMode)), "&"))
}
