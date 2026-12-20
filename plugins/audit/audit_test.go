package audit_test

import (
	"encoding/json"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/audit"
)

func newApp(t *testing.T) core.App {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	audit.MustRegister(app, audit.Config{})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	return app
}

func TestAuditCreateUpdateDelete(t *testing.T) {
	app := newApp(t)

	col := core.NewBaseCollection("notes")
	col.Fields.Add(&core.TextField{Name: "title"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}

	rec := core.NewRecord(col)
	rec.Set("title", "a")
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	rec.Set("title", "b")
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	if err := app.Delete(rec); err != nil {
		t.Fatal(err)
	}

	items, err := app.FindRecordsByFilter(audit.CollectionName, "collection = 'notes'", "created", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 audit entries, got %d", len(items))
	}
	want := []string{"create", "update", "delete"}
	for i, it := range items {
		if it.GetString("event") != want[i] {
			t.Fatalf("entry %d: expected %s, got %s", i, want[i], it.GetString("event"))
		}
	}
}

func TestAuditDoesNotLogItself(t *testing.T) {
	app := newApp(t)
	n, err := app.CountRecords(audit.CollectionName, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = n
	items, _ := app.FindRecordsByFilter(audit.CollectionName, "collection = '"+audit.CollectionName+"'", "", 0, 0)
	if len(items) != 0 {
		t.Fatalf("audit log must not log itself, got %d", len(items))
	}
}

func TestAuditKeepsChangeMarkersButNoValues(t *testing.T) {
	app := newApp(t)
	col := core.NewBaseCollection("demo_entries")
	col.Fields.Add(&core.TextField{Name: "title"}, &core.TextField{Name: "private", Hidden: true})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(col)
	r.Set("title", " synthetic audit fixture value ")
	r.Set("private", "private fixture value")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	r.Set("title", "synthetic new fixture value")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	audit.Write(app, "create", "_test", r.Id, "", "", "", map[string]any{"argument": "should-never-be-stored"})
	rows, err := app.FindAllRecords(audit.CollectionName)
	if err != nil || len(rows) != 3 {
		t.Fatal("unexpected fixture audit rows", err)
	}
	for _, row := range rows {
		var fields map[string]bool
		if err := json.Unmarshal([]byte(row.GetString("diff")), &fields); err != nil || fields["private"] || (!fields["title"] && !fields["argument"]) {
			t.Fatal("unexpected audit diff format", err)
		}
	}
	if n, _, problem, err := audit.Verify(app); n != 3 || problem != "" || err != nil {
		t.Fatal("audit chain failed", n, problem, err)
	}
}
