package fts

import (
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/core"
)

func TestMatchQuery(t *testing.T) {
	cases := map[string]string{
		"quick fo":    `"quick" "fo"*`,
		`" OR *(`:     `"OR"*`,
		"":            "",
		"   ":         "",
		"hello-world": `"hello" "world"*`,
		"café":        `"café"*`,
		"a_b 123":     `"a_b" "123"*`,
	}
	for in, want := range cases {
		if got := matchQuery(in); got != want {
			t.Errorf("matchQuery(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIndexFollowsRecordsAndSchema(t *testing.T) {
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	MustRegister(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })

	col := core.NewBaseCollection("docs")
	col.Fields.Add(&core.TextField{Name: "title"}, &core.TextField{Name: "secret", Hidden: true})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}

	count := func(q string) int {
		var ids []string
		tbl := quote(tableFor(col))
		if err := app.DB().NewQuery("SELECT record_id FROM " + tbl + " WHERE " + tbl + " MATCH {:m}").Bind(dbx.Params{"m": q}).Column(&ids); err != nil {
			t.Fatal(err)
		}
		return len(ids)
	}

	r := core.NewRecord(col)
	r.Set("title", "Quick brown fox")
	r.Set("secret", "hunter2")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	if count(`"quick"`) != 1 {
		t.Fatal("created record must be indexed")
	}
	if count(`"hunter2"`) != 0 {
		t.Fatal("hidden fields must not be indexed")
	}

	r.Set("title", "Slow turtle")
	_ = app.Save(r)
	if count(`"quick"`) != 0 || count(`"turtle"`) != 1 {
		t.Fatal("update must replace the old text")
	}

	col.Fields.Add(&core.TextField{Name: "summary"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	r2 := core.NewRecord(col)
	r2.Set("summary", "kangaroo")
	_ = app.Save(r2)
	if count(`"kangaroo"`) != 1 || count(`"turtle"`) != 1 {
		t.Fatal("index must be rebuilt with the new field and keep old rows")
	}

	_ = app.Delete(r)
	if count(`"turtle"`) != 0 {
		t.Fatal("delete must remove the index row")
	}
}
