package recovery

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/segz7448/novabase/tests"
)

// A damaged log page is found by the full check, reported, and does not count
// against the cheap startup check.
func TestDamagedLogDatabaseIsReportedAfterStartup(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()

	dir := t.TempDir()
	path := filepath.Join(dir, "auxiliary.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"PRAGMA page_size=4096",
		"CREATE TABLE logs(v TEXT)",
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<2000) INSERT INTO logs SELECT printf('%.*c',200,'x') FROM n",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s := &ownerService{app: &dirApp{app, dir}}
	var report bytes.Buffer
	s.watchLogDB(context.Background(), app, &report)
	if report.Len() != 0 {
		t.Fatal("healthy log database reported:", report.String())
	}

	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(bytes.Repeat([]byte{0x5a}, 4096), 10*4096); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if err := s.checkLogDB(context.Background(), false); err != nil {
		t.Fatal("startup check read the damaged page:", err)
	}
	s.watchLogDB(context.Background(), app, &report)
	if !strings.Contains(report.String(), "did not pass its integrity check") {
		t.Fatal("damage was not reported:", report.String())
	}
}

type dirApp struct {
	*tests.TestApp
	dir string
}

func (a *dirApp) DataDir() string { return a.dir }
