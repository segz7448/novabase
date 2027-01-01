package sqliteadvisor

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/core"
)

func TestNormalizeRemovesValues(t *testing.T) {
	for query, want := range map[string]string{
		"SELECT * FROM `items` WHERE `items`.`v2` = 'it''s secret' LIMIT 30": "SELECT * FROM `items` WHERE `items`.`v2` = ? LIMIT ?",
		`select "secret", x'ab12', 4.5e3, 0x1F from t1 -- secret`:            "select ? from t1",
		"select 1 /* secret */ from t where a in (?, ?,?)":                   "select ? from t where a in (?)",
		"select 'unterminated secret":                                        "select ?",
	} {
		if got := normalize(query); got != want {
			t.Fatalf("%q: %q", query, got)
		}
		if strings.Contains(normalize(query), "secret") {
			t.Fatal("value survived", query)
		}
	}
}

func TestAutomaticIndex(t *testing.T) {
	previous := autoMinP95
	autoMinP95 = 0
	defer func() { autoMinP95 = previous }()

	dir := t.TempDir()
	a := New(true)
	a.AutoIndex, a.Profile = true, true
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: dir, HideStartBanner: true, DBConnect: a.Connect})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer app.ClearBootstrap()
	col := core.NewBaseCollection("events")
	col.Fields.Add(&core.TextField{Name: "kind"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB().NewQuery(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<2000)
		INSERT INTO events(id,kind) SELECT printf('%015d',i), 'k'||(i%50) FROM n`).Execute(); err != nil {
		t.Fatal(err)
	}
	read := func() {
		t.Helper()
		for range autoMinCount {
			var ids []struct {
				ID   string `db:"id"`
				Kind string `db:"kind"`
			}
			if err := app.ConcurrentDB().NewQuery("SELECT * FROM `events` WHERE `events`.`kind` = {:k}").Bind(dbx.Params{"k": "k7"}).All(&ids); err != nil || len(ids) != 40 {
				t.Fatal(len(ids), err)
			}
		}
	}
	ctx := context.Background()
	if made, err := a.Optimize(ctx, app); err != nil || made != nil {
		t.Fatal("indexed without evidence", made, err)
	}
	read()
	made, err := a.Optimize(ctx, app)
	if err != nil || made == nil || made.State != "active" {
		t.Fatal(made, err)
	}
	fresh, err := app.FindCollectionByNameOrId("events")
	if err != nil || fresh.GetIndex(made.Name) == "" {
		t.Fatal("index missing from the collection definition", err)
	}
	read()
	if again, err := a.Optimize(ctx, app); err != nil || again != nil {
		t.Fatal("indexed twice", again, err)
	}
	// the owner removes it: it stays removed, across a restart too
	fresh.RemoveIndex(made.Name)
	if err := app.Save(fresh); err != nil {
		t.Fatal(err)
	}
	if err := app.ClearBootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	read()
	if again, err := a.Optimize(ctx, app); err != nil || again != nil {
		t.Fatal("recreated a removed index", again, err)
	}
	if list := autoIndexes(app); len(list) != 1 || list[0].State != "removed" {
		t.Fatalf("%+v", list)
	}
	var r report
	a.readProfile(&r)
	if len(r.Profile) == 0 || r.Profile[0].P95Micros <= 0 || r.Profile[0].P50Micros > float64(time.Minute) {
		t.Fatalf("%+v", r.Profile)
	}
	for _, p := range r.Profile {
		if strings.Contains(p.SQL, "k7") || strings.Contains(p.SQL, filepath.Base(dir)) {
			t.Fatal("value in profile", p.SQL)
		}
	}
}
