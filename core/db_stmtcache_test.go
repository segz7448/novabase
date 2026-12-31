//go:build !no_default_driver

package core

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func openCached(t *testing.T) *sql.DB {
	t.Helper()
	db, err := DefaultDBConnect(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db.DB()
}

func rowStrings(t *testing.T, rows *sql.Rows) string {
	t.Helper()
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	out := []string{strings.Join(cols, ",")}
	for rows.Next() {
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimSpace(fmt.Sprintln(values...)))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "|")
}

func TestStmtCacheKeepsAnswersExact(t *testing.T) {
	db := openCached(t)
	ctx := context.Background()
	conn, err := db.Conn(ctx) // one connection, so every repeat hits the cache
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	var cached bool
	if err := conn.Raw(func(c any) error { _, cached = c.(*cachingConn); return nil }); err != nil {
		t.Fatal(err)
	}
	if !cached {
		t.Fatal("expected the caching connection")
	}

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	query := func(q string, args ...any) string {
		t.Helper()
		rows, err := conn.QueryContext(ctx, q, args...)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return rowStrings(t, rows)
	}
	expect := func(got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}

	exec("CREATE TABLE a (id INTEGER PRIMARY KEY, name TEXT UNIQUE)")
	const all = "SELECT * FROM a ORDER BY id"
	const insert = "INSERT INTO a (id, name) VALUES (?, ?)"
	expect(query(all), "id,name")
	exec(insert, 1, "one")
	exec(insert, 2, nil)
	expect(query(all), "id,name|1 one|2 <nil>")

	// a failed run leaves the kept statement usable and no old value behind
	if _, err := conn.ExecContext(ctx, insert, 3, "one"); err == nil {
		t.Fatal("expected a unique violation")
	}
	exec(insert, 3, "three")
	expect(query("SELECT name FROM a WHERE id = ?", 3), "name|three")
	expect(query("SELECT name FROM a WHERE id = ?", 99), "name")
	if _, err := conn.ExecContext(ctx, insert, 4); err == nil {
		t.Fatal("expected a missing argument error")
	}

	// schema changes replan the kept statements
	exec("ALTER TABLE a ADD COLUMN extra TEXT DEFAULT 'x'")
	expect(query(all), "id,name,extra|1 one x|2 <nil> x|3 three x")
	exec("DROP TABLE a")
	if _, err := conn.QueryContext(ctx, all); err == nil {
		t.Fatal("expected a missing table error")
	}
	if _, err := conn.ExecContext(ctx, insert, 1, "one"); err == nil {
		t.Fatal("expected a missing table error")
	}
	exec("CREATE TABLE a (name TEXT, id INTEGER PRIMARY KEY)")
	exec(insert, 5, "five")
	expect(query(all), "name,id|five 5")

	// the same statement can be open twice
	exec(insert, 6, "six")
	outer, err := conn.QueryContext(ctx, all)
	if err != nil {
		t.Fatal(err)
	}
	if !outer.Next() {
		t.Fatal("no first row")
	}
	expect(query(all), "name,id|five 5|six 6")
	if !outer.Next() || outer.Next() {
		t.Fatal("the outer rows lost their place")
	}
	outer.Close()

	// a rolled back transaction leaves nothing behind
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, insert, 7, "seven"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	expect(query("SELECT count(*) c FROM a"), "c|2")

	// the cache stays bounded and keeps working past its size
	for i := range stmtCacheSize * 3 {
		expect(query(fmt.Sprintf("SELECT %d AS v", i)), fmt.Sprintf("v|%d", i))
	}
	if err := conn.Raw(func(c any) error {
		if n := len(c.(*cachingConn).stmts); n > stmtCacheSize {
			return fmt.Errorf("kept %d statements", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStmtCacheConcurrentWriters(t *testing.T) {
	db := openCached(t)
	if _, err := db.Exec("CREATE TABLE c (id INTEGER PRIMARY KEY, n INTEGER); INSERT INTO c VALUES (1, 0)"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				if _, err := db.Exec("UPDATE c SET n = n + ? WHERE id = ?", 1, 1); err != nil {
					t.Error(err)
					return
				}
				var n int
				if err := db.QueryRow("SELECT n FROM c WHERE id = ?", 1).Scan(&n); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	var n int
	if err := db.QueryRow("SELECT n FROM c WHERE id = ?", 1).Scan(&n); err != nil || n != 800 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestCacheableSQL(t *testing.T) {
	for query, want := range map[string]bool{
		"SELECT 1":                 true,
		"  update a set b=1;":      true,
		"INSERT INTO a VALUES (?)": true,
		"SELECT 1; DELETE FROM a":  false,
		"PRAGMA wal_checkpoint":    false,
		"CREATE TABLE a (id)":      false,
		"VACUUM":                   false,
		"SELECT '" + strings.Repeat("a", stmtCacheMaxSQL) + "'": false,
	} {
		if got := cacheableSQL(query); got != want {
			t.Errorf("cacheableSQL(%.40q) = %v", query, got)
		}
	}
}
