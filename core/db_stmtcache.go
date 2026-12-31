//go:build !no_default_driver

package core

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"os"
	"reflect"
	"strings"
	"sync"
)

// The SQLite driver parses and plans a statement again on every call. Record
// requests repeat the same few statements, so each connection keeps the ones it
// has prepared and runs them again with new values. SQLite still replans a kept
// statement by itself after a schema change, and results, locking and
// durability are the same as without it. NOVABASE_STMT_CACHE=0 turns it off.
const (
	stmtCacheDriver = "novabase-sqlite"
	stmtCacheSize   = 64      // statements kept per connection
	stmtCacheMaxSQL = 8 << 10 // longer statements are rarely repeated
)

var registerStmtCache = sync.OnceValues(func() (string, error) {
	if os.Getenv("NOVABASE_STMT_CACHE") == "0" {
		return "sqlite", nil
	}
	// the registered driver instance carries the custom SQL functions
	db, err := sql.Open("sqlite", "")
	if err != nil {
		return "", err
	}
	defer db.Close()
	sql.Register(stmtCacheDriver, cachingDriver{db.Driver()})
	return stmtCacheDriver, nil
})

type cachingDriver struct{ base driver.Driver }

func (d cachingDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	base, ok := c.(sqliteConn)
	if !ok {
		return c, nil
	}
	return &cachingConn{sqliteConn: base, stmts: map[string]*cachedStmt{}}, nil
}

// sqliteConn is what database/sql uses on a driver connection.
type sqliteConn interface {
	driver.Conn
	driver.ConnPrepareContext
	driver.ConnBeginTx
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

type cachedStmt struct {
	stmt driver.Stmt
	used uint64
	busy bool // its rows are still open
}

// database/sql never calls one connection from two goroutines at once, so the
// map needs no lock of its own.
type cachingConn struct {
	sqliteConn
	stmts map[string]*cachedStmt
	clock uint64
}

// cacheableSQL reports whether query is a single data statement.
func cacheableSQL(query string) bool {
	if len(query) > stmtCacheMaxSQL {
		return false
	}
	q := strings.TrimRight(strings.TrimSpace(query), "; \t\r\n")
	if len(q) < 6 || strings.IndexByte(q, ';') >= 0 {
		return false
	}
	switch strings.ToUpper(q[:6]) {
	case "SELECT", "INSERT", "UPDATE", "DELETE":
		return true
	}
	return false
}

// lease returns a prepared statement that is free to run, or nil when the
// query has to take the uncached path.
func (c *cachingConn) lease(ctx context.Context, query string) (*cachedStmt, error) {
	if !cacheableSQL(query) {
		return nil, nil
	}
	c.clock++
	if s := c.stmts[query]; s != nil {
		if s.busy {
			return nil, nil
		}
		s.used, s.busy = c.clock, true
		return s, nil
	}
	if len(c.stmts) >= stmtCacheSize && !c.evict() {
		return nil, nil
	}
	stmt, err := c.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	s := &cachedStmt{stmt: stmt, used: c.clock, busy: true}
	c.stmts[query] = s
	return s, nil
}

func (c *cachingConn) evict() bool {
	var oldest string
	var found *cachedStmt
	for query, s := range c.stmts {
		if !s.busy && (found == nil || s.used < found.used) {
			oldest, found = query, s
		}
	}
	if found == nil {
		return false
	}
	delete(c.stmts, oldest)
	_ = found.stmt.Close()
	return true
}

func (c *cachingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	s, err := c.lease(ctx, query)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return c.sqliteConn.ExecContext(ctx, query, args)
	}
	defer func() { s.busy = false }()
	return s.stmt.(driver.StmtExecContext).ExecContext(ctx, args)
}

func (c *cachingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	s, err := c.lease(ctx, query)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return c.sqliteConn.QueryContext(ctx, query, args)
	}
	rows, err := s.stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
	if err != nil {
		s.busy = false
		return nil, err
	}
	typed, ok := rows.(sqliteRows)
	if !ok {
		s.busy = false
		_ = rows.Close()
		return c.sqliteConn.QueryContext(ctx, query, args)
	}
	return &cachedRows{sqliteRows: typed, stmt: s}, nil
}

func (c *cachingConn) Close() error {
	for _, s := range c.stmts {
		_ = s.stmt.Close()
	}
	clear(c.stmts)
	return c.sqliteConn.Close()
}

// sqliteRows keeps the column type information visible through the wrapper.
type sqliteRows interface {
	driver.Rows
	ColumnTypeDatabaseTypeName(index int) string
	ColumnTypeLength(index int) (int64, bool)
	ColumnTypeNullable(index int) (bool, bool)
	ColumnTypePrecisionScale(index int) (int64, int64, bool)
	ColumnTypeScanType(index int) reflect.Type
}

type cachedRows struct {
	sqliteRows
	stmt *cachedStmt
}

func (r *cachedRows) Close() error {
	err := r.sqliteRows.Close()
	r.stmt.busy = false
	return err
}
