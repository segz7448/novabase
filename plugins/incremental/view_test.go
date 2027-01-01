package incremental

import (
	"context"
	"errors"
	"testing"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
	"github.com/spf13/cobra"
)

func TestMaterializedCountTracksWritesAndRollback(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	Register(app, &cobra.Command{})
	ctx := context.Background()
	c := core.NewBaseCollection("incremental_tasks")
	c.Fields.Add(&core.TextField{Name: "status"}, &core.TextField{Name: "note"})
	if err = app.Save(c); err != nil {
		t.Fatal(err)
	}
	add := func(value string) *core.Record {
		t.Helper()
		r := core.NewRecord(c)
		r.Set("status", value)
		if err := app.Save(r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	a := add("open")
	b := add("closed")
	add("open")
	if _, err = Create(ctx, app, "status_buckets", c.Id, "status"); err != nil {
		t.Fatal(err)
	}
	check := func(want map[string]int64) {
		t.Helper()
		groups, err := Read(ctx, app, "status_buckets")
		if err != nil || len(groups) != len(want) {
			t.Fatalf("groups: %v %v", groups, err)
		}
		for _, g := range groups {
			if g.Key == nil || g.Count != want[*g.Key] {
				t.Fatalf("wrong group: %v %v", g, want)
			}
		}
	}
	check(map[string]int64{"open": 2, "closed": 1})
	change, err := app.FindCollectionByNameOrId(c.Id)
	if err != nil {
		t.Fatal(err)
	}
	change.Fields.RemoveByName("status")
	if err = app.Save(change); err == nil {
		t.Fatal("deleted a group field while its view was active")
	}
	if err = app.Delete(c); err == nil {
		t.Fatal("deleted a source while its view was active")
	}
	check(map[string]int64{"open": 2, "closed": 1})
	a.Set("status", "closed")
	if err = app.Save(a); err != nil {
		t.Fatal(err)
	}
	b.Set("note", "non-group change")
	if err = app.Save(b); err != nil {
		t.Fatal(err)
	}
	check(map[string]int64{"open": 1, "closed": 2})
	if err = app.Delete(b); err != nil {
		t.Fatal(err)
	}
	uncommitted := errors.New("abort")
	if err = app.RunInTransaction(func(tx core.App) error {
		r := core.NewRecord(c)
		r.Set("status", "discarded")
		if err := tx.Save(r); err != nil {
			return err
		}
		return uncommitted
	}); !errors.Is(err, uncommitted) {
		t.Fatal(err)
	}
	check(map[string]int64{"open": 1, "closed": 1})
	if err = app.Delete(a); err != nil {
		t.Fatal(err)
	}
	check(map[string]int64{"open": 1})
	if _, err = Create(ctx, app, "status_buckets", c.Id, "status"); err == nil {
		t.Fatal("overwrote an existing view")
	}
	if _, err = Create(ctx, app, "bad;view", c.Id, "status"); err == nil {
		t.Fatal("accepted an invalid identifier")
	}
	if _, err = app.DB().NewQuery(`DROP TRIGGER _nb_iv_status_buckets_update`).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err = Read(ctx, app, "status_buckets"); err == nil {
		t.Fatal("reported potentially stale counts after source change")
	}
	if err = Drop(ctx, app, "status_buckets"); err != nil {
		t.Fatal(err)
	}
	if _, err = Read(ctx, app, "status_buckets"); err == nil {
		t.Fatal("dropped view remains readable")
	}
}

func TestViewAllowsUnrelatedCollectionEdits(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	Register(app, &cobra.Command{})
	c := core.NewBaseCollection("edit_while_viewed")
	c.Fields.Add(&core.TextField{Name: "status"})
	if err = app.Save(c); err != nil {
		t.Fatal(err)
	}
	if _, err = Create(context.Background(), app, "edits", c.Id, "status"); err != nil {
		t.Fatal(err)
	}
	rule := ""
	c.ListRule = &rule
	if err = app.Save(c); err != nil {
		t.Fatalf("access rule change refused: %v", err)
	}
	c.Fields.Add(&core.TextField{Name: "note"})
	if err = app.Save(c); err != nil {
		t.Fatalf("unrelated field refused: %v", err)
	}
	c.Fields.GetByName("note").(*core.TextField).Name = "memo"
	if err = app.Save(c); err != nil {
		t.Fatalf("unrelated rename refused: %v", err)
	}
	c.Fields.RemoveByName("memo")
	if err = app.Save(c); err != nil {
		t.Fatalf("unrelated removal refused: %v", err)
	}
	record := core.NewRecord(c)
	record.Set("status", "still counted")
	if err = app.Save(record); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = app.DB().NewQuery("SELECT n FROM _nb_iv_edits WHERE group_key='still counted'").Row(&n); err != nil || n != 1 {
		t.Fatalf("view stopped following writes: %d %v", n, err)
	}
	for name, change := range map[string]func(*core.Collection){
		"group rename":      func(x *core.Collection) { x.Fields.GetByName("status").(*core.TextField).Name = "state" },
		"collection rename": func(x *core.Collection) { x.Name = "renamed_while_viewed" },
	} {
		x, err := app.FindCollectionByNameOrId(c.Id)
		if err != nil {
			t.Fatal(err)
		}
		change(x)
		if err = app.Save(x); err == nil {
			t.Fatalf("%s allowed", name)
		}
	}
}
