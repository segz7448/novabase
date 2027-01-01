package reactive

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
)

func TestOnlyReadQueriesAreSaved(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	Register(app, time.Millisecond)
	if err := ensureCollection(app); err != nil {
		t.Fatal(err)
	}
	col, err := app.FindCollectionByNameOrId(Collection)
	if err != nil {
		t.Fatal(err)
	}
	if col.ListRule != nil || col.CreateRule != nil {
		t.Fatal("saved queries must be superuser only")
	}
	save := func(name, sql string) error {
		r := core.NewRecord(col)
		r.Set("name", name)
		r.Set("sql", sql)
		return app.Save(r)
	}
	for _, sql := range []string{
		"delete from _superusers", "with a as (select 1) delete from _superusers",
		"select 1; delete from _superusers", "pragma query_only=0", "attach 'x' as y",
		"select * from missing_table", "select 1 as a, 2 as a", "select $1",
	} {
		if err := save("bad", sql); err == nil {
			t.Fatal("saved", sql)
		}
	}
	if err := save("Bad Name", "select 1"); err == nil {
		t.Fatal("bad name saved")
	}
	if err := save("mine", "select :auth_id as id, :auth_collection as kind;"); err != nil {
		t.Fatal(err)
	}
}

func TestResultLimits(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	Register(app, time.Millisecond)
	if err := ensureCollection(app); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		"with recursive n(i) as (select 1 union all select i+1 from n where i<2000) select i from n": "1000 rows",
		"with recursive n(i) as (select 1 union all select i+1 from n) select count(*) as c from n":  "",
	} {
		err := check(context.Background(), app, query)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatal(query, err)
		}
	}
}
