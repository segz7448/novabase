package fts

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

func TestTransactionalIndexAndQueryModes(t *testing.T) {
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	MustRegister(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	public := `published = true`
	c := core.NewBaseCollection("articles")
	c.ListRule = &public
	c.Fields.Add(&core.TextField{Name: "title"}, &core.TextField{Name: "body"}, &core.BoolField{Name: "published"})
	if err := app.Save(c); err != nil {
		t.Fatal(err)
	}
	stmt := `INSERT INTO articles (id,title,body,published) VALUES ('d1','Café quick fox','<b>quick fox</b>',1),('d2','quick slow fox','bodymatch',1),('d3','quick fox','private row',0),('d4','quick foxes','bodymatch',1)`
	if err := app.RunInTransaction(func(tx core.App) error {
		_, err := tx.DB().NewQuery(stmt).Execute()
		if err != nil {
			return err
		}
		return errors.New("rollback fixture")
	}); err == nil {
		t.Fatal("expected rollback")
	}
	if ids, err := Rank(app, c, "quick", 10); err != nil || len(ids) != 0 {
		t.Fatalf("rollback left index rows: %v %v", ids, err)
	}
	if _, err := app.DB().NewQuery(stmt).Execute(); err != nil {
		t.Fatal(err)
	}
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: router}); err != nil {
		t.Fatal(err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	get := func(q string, status int) (out struct {
		Items []struct {
			Snippet string
			Record  struct{ ID string }
		}
	}) {
		t.Helper()
		r := httptest.NewRecorder()
		mux.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/api/novabase/search/articles?"+q, nil))
		if r.Code != status {
			t.Fatalf("%s: %d %s", q, r.Code, r.Body.String())
		}
		if status == 200 {
			if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	if n := len(get("q=quick+fox", 200).Items); n != 3 {
		t.Fatalf("prefix count %d", n)
	}
	if n := len(get("q=quick+fox&mode=exact&field=title", 200).Items); n != 2 {
		t.Fatalf("exact count %d", n)
	}
	got := get("q=quick+fox&mode=phrase&field=body", 200).Items
	if len(got) != 1 || got[0].Record.ID != "d1" || !strings.Contains(got[0].Snippet, "&lt;b&gt;<mark>quick fox</mark>&lt;/b&gt;") {
		t.Fatalf("unexpected phrase/snippet %+v", got)
	}
	get("q=quick&mode=wrong", 400)
	get("q=quick&field=published", 400)
	if n := len(get("q=cafe", 200).Items); n != 1 {
		t.Fatalf("accent count %d", n)
	}
	for _, sql := range []string{`UPDATE articles SET title='distinct turtle' WHERE id='d2'`, `DELETE FROM articles WHERE id='d4'`, `INSERT OR REPLACE INTO articles(id,title,body,published) VALUES('d3','other turtle','bodymatch',1)`} {
		if _, err := app.DB().NewQuery(sql).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	if len(get("q=quick", 200).Items) != 1 || len(get("q=turtle", 200).Items) != 2 {
		t.Fatal("raw SQL index did not track changes")
	}
	c.Fields.GetByName("title").SetHidden(true)
	if err := app.Save(c); err != nil {
		t.Fatal(err)
	}
	if len(get("q=turtle", 200).Items) != 0 || len(get("q=bodymatch", 200).Items) != 2 {
		t.Fatal("hide did not replace index")
	}
	if err := app.ClearBootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if ids, err := Rank(app, c, "bodymatch", 10); err != nil || len(ids) != 2 {
		t.Fatalf("restart lost index: %v %v", ids, err)
	}
	if err := app.Delete(c); err != nil {
		t.Fatal(err)
	}
	if app.HasTable(tableFor(c)) || app.HasTable(tableFor(c)+"_map") || ready(app, c) {
		t.Fatal("delete left index objects")
	}
}

func TestLegacyIndexBackfill(t *testing.T) {
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	c := core.NewBaseCollection("legacydocs")
	c.Fields.Add(&core.TextField{Name: "title"})
	if err := app.Save(c); err != nil {
		t.Fatal(err)
	}
	tbl := quote(tableFor(c))
	for _, q := range []string{
		"CREATE VIRTUAL TABLE " + tbl + " USING fts5(record_id UNINDEXED,title,tokenize='unicode61 remove_diacritics 2',prefix='2 3')",
		"CREATE TABLE " + quote(tableFor(c)+"_map") + " (rid INTEGER PRIMARY KEY, record_id TEXT NOT NULL UNIQUE)",
		"INSERT INTO " + tbl + "(record_id,title) VALUES('stale','stalefixture')",
		"INSERT INTO legacydocs(id,title) VALUES('current','findfixture')",
	} {
		if _, err := app.DB().NewQuery(q).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.ClearBootstrap(); err != nil {
		t.Fatal(err)
	}
	MustRegister(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if ids, err := Rank(app, c, "findfixture", 10); err != nil || len(ids) != 1 || ids[0] != "current" {
		t.Fatalf("backfill: %v %v", ids, err)
	}
	if ids, err := Rank(app, c, "stalefixture", 10); err != nil || len(ids) != 0 {
		t.Fatalf("stale index: %v %v", ids, err)
	}
}
