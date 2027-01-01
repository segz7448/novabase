package pgwire

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// OpenReadOnly opens one private connection to the data database in dataDir.
// The file is opened read-only, so no statement can change it, and no other
// database can be attached. Close both when done.
func OpenReadOnly(ctx context.Context, dataDir string) (*sql.DB, *sql.Conn, error) {
	path, err := filepath.Abs(filepath.Join(dataDir, "data.db"))
	if err != nil {
		return nil, nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String() +
		"?mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)&_defensive=1"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, nil, err
	}
	conn, err := db.Conn(ctx)
	if err == nil {
		_, err = sqlite.Limit(conn, sqlite3.SQLITE_LIMIT_ATTACHED, 0)
	}
	if err == nil {
		// one value can be no larger than a whole result
		_, err = sqlite.Limit(conn, sqlite3.SQLITE_LIMIT_LENGTH, maxResultBytes)
	}
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	return db, conn, nil
}

// SingleSelect returns query without its trailing semicolon when it is exactly
// one SELECT, WITH or VALUES statement.
func SingleSelect(query string) (string, bool) {
	s := split(query)
	if len(s) != 1 || s[0].params != 0 {
		return "", false
	}
	switch s[0].keyword {
	case "SELECT", "WITH", "VALUES":
		return s[0].text, true
	}
	return "", false
}
