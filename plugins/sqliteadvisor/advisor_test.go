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
		"SELECT * FROM `items` WHERE `items`.`category` = ? ORDER BY `other`.`label` ASC",
		"SELECT * FROM `items` WHERE `items`.`category` = ? ORDER BY `items`.`label` ASC, `items`.`id` DESC",
		"SELECT * FROM `items` WHERE `items`.`category` = ? ORDER BY `items`.`label` ASC -- comment",
		"SELECT * FROM `items` WHERE `items`.`category` = ? ORDER BY RANDOM()",
		"SELECT * FROM `items` WHERE `items`.`category` = ? ORDER BY `items`.`category` ASC",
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
	s := a.groups[key{table: "items", field: "category"}]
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
	if s := a.groups[key{table: "items", field: "category"}]; s == nil || s.n != 1 {
		t.Fatal("no observed read")
	}
	status, ddl := explain(ctx, db, key{table: "items", field: "category"}, "text")
	if status != "scan" || ddl == "" {
		t.Fatalf("scan: %s %s", status, ddl)
	}
	if _, err := db.NewQuery(ddl).Execute(); err != nil {
		t.Fatal(err)
	}
	if status, ddl = explain(ctx, db, key{table: "items", field: "category"}, "text"); status != "indexed" || ddl != "" {
		t.Fatalf("index: %s %s", status, ddl)
	}
}

func TestOrderedProbeMeasuresIndexAndSortSeparately(t *testing.T) {
	a := New(true)
	db, err := a.Connect(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.NewQuery(`CREATE TABLE items (category TEXT, score INT)`).Execute(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	asc := key{table: "items", field: "category", order: "score", direction: "ASC"}
	desc := asc
	desc.direction = "DESC"
	for _, k := range []key{asc, desc} {
		var rows []struct {
			Category string
			Score    int
		}
		q := "SELECT * FROM `items` WHERE `items`.`category` = {:value} ORDER BY `items`.`score` " + k.direction + " LIMIT 30"
		if err := db.NewQuery(q).Bind(dbx.Params{"value": "synthetic"}).All(&rows); err != nil {
			t.Fatal(err)
		}
		if got := a.groups[k]; got == nil || got.n != 1 {
			t.Fatalf("wrong group for %v: %v", k, got)
		}
	}
	if _, err := db.NewQuery(`CREATE INDEX single_filter ON items (category)`).Execute(); err != nil {
		t.Fatal(err)
	}
	status, ddl := explain(ctx, db, asc, "text")
	if status != "sort" || ddl == "" {
		t.Fatalf("expected separate sort with a filter index, got %q %q", status, ddl)
	}
	if status, other := explain(ctx, db, desc, "text"); status != "sort" || other != ddl {
		t.Fatalf("directions propose different indexes: %q %q vs %q", status, other, ddl)
	}
	if _, err := db.NewQuery(ddl).Execute(); err != nil {
		t.Fatal(err)
	}
	for _, k := range []key{asc, desc} {
		if status, ddl := explain(ctx, db, k, "text"); status != "indexed" || ddl != "" {
			t.Fatalf("index did not cover %v: %q %q", k, status, ddl)
		}
	}
}
