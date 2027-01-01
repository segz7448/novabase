//go:build !no_default_driver

package core

import (
	"database/sql"
	"path/filepath"
	"strconv"

	"github.com/pocketbase/dbx"
	_ "modernc.org/sqlite"
)

// WALAutoCheckpoint, when >= 0, sets the wal_autocheckpoint pragma of every new
// data.db connection (0 turns the writer-side checkpoint off). Turbo Engine X100
// sets it to 0 and runs checkpoints from a background goroutine instead, so a
// write never stalls while the WAL is copied into the database file. Default -1
// keeps the SQLite default (1000 pages).
//
// It never applies to auxiliary.db: nothing else checkpoints the request log
// database between the daily optimize job, and its writes are already batched
// off the request path.
var WALAutoCheckpoint = -1

func DefaultDBConnect(dbPath string) (*dbx.DB, error) {
	// Note: the busy_timeout pragma must be first because
	// the connection needs to be set to block on busy before WAL mode
	// is set in case it hasn't been already set by another connection.
	pragmas := "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=journal_size_limit(200000000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-32000)&_defensive=1"

	if WALAutoCheckpoint >= 0 && filepath.Base(dbPath) != auxDBFilename {
		pragmas += "&_pragma=wal_autocheckpoint(" + strconv.Itoa(WALAutoCheckpoint) + ")"
	}

	driverName, err := registerStmtCache()
	if err != nil {
		return nil, err
	}

	sqlDB, err := sql.Open(driverName, dbPath+pragmas)
	if err != nil {
		return nil, err
	}

	// the query builder picks its SQL dialect from the "sqlite" name
	return dbx.NewFromDB(sqlDB, "sqlite"), nil
}
