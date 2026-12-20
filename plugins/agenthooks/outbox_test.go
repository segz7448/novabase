package agenthooks_test

import (
	"errors"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/agenthooks"
	"github.com/segz7448/novabase/plugins/queues"
)

func TestDurableOutboxSharesRecordTransaction(t *testing.T) {
	t.Setenv("NB_CRYPT_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir()})
	queues.MustRegister(app)
	agenthooks.MustRegister(app, agenthooks.Config{Durable: true})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	col := core.NewBaseCollection("orders")
	col.Fields.Add(&core.TextField{Name: "item"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	addHook(t, app, "webhook", "http://127.0.0.1:1", []string{"create", "update", "delete"})
	count := func(want int) {
		t.Helper()
		r, err := app.FindAllRecords(queues.JobsCollection)
		if err != nil || len(r) != want {
			t.Fatalf("wanted %d persisted jobs, got %d: %v", want, len(r), err)
		}
	}
	rec := core.NewRecord(col)
	rec.Set("item", "fixture")
	rollback := errors.New("rollback fixture")
	if err := app.RunInTransaction(func(tx core.App) error {
		if err := tx.Save(rec); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	count(0)
	if _, err := app.FindRecordById(col, rec.Id); err == nil {
		t.Fatal("record survived rollback")
	}
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	count(1)
	rec.Set("item", "changed")
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	count(2)
	if err := app.Delete(rec); err != nil {
		t.Fatal(err)
	}
	count(3)
	// Force the enqueue to fail. The companion record write must roll back.
	if _, err := app.DB().NewQuery(`DROP TABLE _nb_jobs`).Execute(); err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(col)
	r.Set("item", "must roll back")
	if err := app.Save(r); err == nil {
		t.Fatal("save succeeded despite missing durable outbox")
	}
	if _, err := app.FindRecordById(col, r.Id); err == nil {
		t.Fatal("record survived outbox failure")
	}
}
