package audit_test

import (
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
