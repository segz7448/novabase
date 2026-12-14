package sqliteadvisor

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
)

func TestObserverOnlyStoresKnownShape(t *testing.T) {
	a := New(true)
	for _, q := range []string{
		"SELECT * FROM `items` WHERE `items`.`category` = 'private value'",
		"SELECT * FROM `items` WHERE `items`.`category` = ? OR 1=1",
		"SELECT * FROM `items` WHERE `other`.`category` = ?",
		"SELECT `other`.* FROM `items` WHERE `items`.`category` = ?",
		"SELECT * FROM `items` JOIN `other` WHERE `items`.`category` = ?",
		"SELECT * FROM `items` WHERE `items`.`category` = ? -- comment",
	} {
		a.observe(time.Second, q, nil)
	}
	q := "SELECT `items`.* FROM `items` WHERE `items`.`category` = ? LIMIT 30 OFFSET 30"
	a.observe(time.Second, q, errors.New("failure"))
	if len(a.groups) != 0 {
		t.Fatalf("unexpected retained groups: %v", a.groups)
	}
	for x := range sampleSize + 30 {
		a.observe(time.Duration(x)*time.Millisecond, q, nil)
	}
	s := a.groups[key{"items", "category"}]
	if s == nil || s.n != sampleSize+30 || s.window[29] != time.Duration(sampleSize+29)*time.Millisecond {
		t.Fatalf("bad sample ring: %v", s)
	}
	for x := range maxGroups + 5 {
		a.observe(time.Second, fmt.Sprintf("SELECT * FROM `items` WHERE `items`.`field_%d` = ?", x), nil)
	}
	if len(a.groups) != maxGroups || a.skipped != 6 {
		t.Fatalf("group budget not enforced: %d, %d", len(a.groups), a.skipped)
	}
}

func TestLivePlannerAndDisabledConnector(t *testing.T) {
	ctx := context.Background()
	disabled := New(false)
	off, err := disabled.Connect(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer off.Close()
	if off.QueryObserveFunc != nil {
		t.Fatal("disabled connector installed a callback")
	}
	a := New(true)
	db, err := a.Connect(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	clone := db.WithContext(ctx)
	if clone.QueryObserveFunc == nil {
		t.Fatal("observation lost in clone")
	}
	if _, err := db.NewQuery(`CREATE TABLE "items" ( "category" TEXT, "label" TEXT)`).Execute(); err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Category string `db:"category"`
	}
	if err := clone.NewQuery("SELECT * FROM `items` WHERE `items`.`category` = {:secret}").Bind(dbx.Params{"secret": "synthetic value"}).All(&rows); err != nil {
		t.Fatal(err)
	}
	if s := a.groups[key{"items", "category"}]; s == nil || s.n != 1 {
		t.Fatal("no observed read")
	}
	status, ddl := explain(ctx, db, "items", "category", "text")
	if status != "scan" || ddl == "" {
		t.Fatalf("scan: %s %s", status, ddl)
	}
	if _, err := db.NewQuery(ddl).Execute(); err != nil {
		t.Fatal(err)
	}
	if status, ddl = explain(ctx, db, "items", "category", "text"); status != "indexed" || ddl != "" {
		t.Fatalf("index: %s %s", status, ddl)
	}
}
