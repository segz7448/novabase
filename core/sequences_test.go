package core_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
)

func numberedCollection(t *testing.T, app core.App, name string, min, max *float64) *core.Collection {
	c := core.NewBaseCollection(name)
	c.Fields.Add(
		&core.NumberField{Name: "number", AutoNumber: true, Required: true, Min: min, Max: max},
		&core.TextField{Name: "title", Required: true},
	)
	if err := app.Save(c); err != nil {
		t.Fatal(err)
	}
	return c
}

func create(app core.App, c *core.Collection, title string) (*core.Record, error) {
	r := core.NewRecord(c)
	r.Set("title", title)
	return r, app.Save(r)
}

func mustNumber(t *testing.T, app core.App, c *core.Collection, want int) *core.Record {
	t.Helper()
	r, err := create(app, c, "x")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := app.FindRecordById(c, r.Id)
	if err != nil {
		t.Fatal(err)
	}
	if r.GetInt("number") != want || stored.GetInt("number") != want {
		t.Fatalf("want %d, got %d in memory and %d stored", want, r.GetInt("number"), stored.GetInt("number"))
	}
	return stored
}

func TestAutoNumberSequence(t *testing.T) {
	app, _ := tests.NewTestApp()
	defer app.Cleanup()
	c := numberedCollection(t, app, "invoices", nil, nil)

	first := mustNumber(t, app, c, 1)
	second := mustNumber(t, app, c, 2)

	// neither Set nor the modifiers can write it
	second.Set("number", 500)
	second.Set("number+", 5)
	second.Set("number-", 1)
	if err := app.Save(second); err != nil || second.GetInt("number") != 2 {
		t.Fatalf("number changed: %v %d", err, second.GetInt("number"))
	}
	forged := core.NewRecord(c)
	forged.Set("title", "forged")
	forged.Load(map[string]any{"number": 900})
	if err := app.Save(forged); err != nil || forged.GetInt("number") != 3 {
		t.Fatalf("client value used: %v %d", err, forged.GetInt("number"))
	}

	// a failed validation does not use a number up
	if _, err := create(app, c, ""); err == nil {
		t.Fatal("expected validation error")
	}
	mustNumber(t, app, c, 4)

	// a rolled back transaction gives the number back, also on resave
	var reused *core.Record
	rollback := errors.New("rollback")
	if err := app.RunInTransaction(func(tx core.App) error {
		var err error
		reused, err = create(tx, c, "rolled back")
		if err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	mustNumber(t, app, c, 5)
	if err := app.Save(reused); err != nil || reused.GetInt("number") != 6 {
		t.Fatalf("resave after rollback: %v %d", err, reused.GetInt("number"))
	}

	// deleted numbers are not handed out again, even the newest and the oldest
	for _, r := range []*core.Record{first, reused} {
		if err := app.Delete(r); err != nil {
			t.Fatal(err)
		}
	}
	mustNumber(t, app, c, 7)

	// Go imports keep their number and move the counter past it
	imported := core.NewRecord(c)
	imported.Set("title", "imported")
	imported.SetRaw("number", float64(100))
	if err := app.Save(imported); err != nil || imported.GetInt("number") != 100 {
		t.Fatalf("import: %v %d", err, imported.GetInt("number"))
	}
	mustNumber(t, app, c, 101)

	if err := app.TruncateCollection(c); err != nil {
		t.Fatal(err)
	}
	mustNumber(t, app, c, 102)

	// dropping the collection drops its counter
	if err := app.Delete(c); err != nil {
		t.Fatal(err)
	}
	mustNumber(t, app, numberedCollection(t, app, "invoices", nil, nil), 1)
}

func TestAutoNumberStartLimitAndExistingData(t *testing.T) {
	app, _ := tests.NewTestApp()
	defer app.Cleanup()
	min, max := 1000.0, 1001.0
	c := numberedCollection(t, app, "orders", &min, &max)
	mustNumber(t, app, c, 1000)
	mustNumber(t, app, c, 1001)
	if _, err := create(app, c, "over"); err == nil {
		t.Fatal("expected the sequence to be exhausted")
	}

	old := core.NewBaseCollection("legacy")
	old.Fields.Add(&core.NumberField{Name: "number"}, &core.TextField{Name: "title"})
	if err := app.Save(old); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{7, 41} {
		r := core.NewRecord(old)
		r.Set("number", n)
		if err := app.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	toggle := func(on bool) {
		old.Fields.GetByName("number").(*core.NumberField).AutoNumber = on
		if err := app.Save(old); err != nil {
			t.Fatal(err)
		}
	}
	toggle(true)
	mustNumber(t, app, old, 42)

	// values written while numbering was off are not repeated
	toggle(false)
	r := core.NewRecord(old)
	r.Set("number", 90)
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	toggle(true)
	mustNumber(t, app, old, 91)

	// renames keep the counter
	old.Name = "renamed"
	old.Fields.GetByName("number").SetName("serial")
	if err := app.Save(old); err != nil {
		t.Fatal(err)
	}
	next, err := create(app, old, "after rename")
	if err != nil || next.GetInt("serial") != 92 {
		t.Fatalf("after rename: %v %d", err, next.GetInt("serial"))
	}
}

func TestAutoNumberConcurrent(t *testing.T) {
	app, _ := tests.NewTestApp()
	defer app.Cleanup()
	c := numberedCollection(t, app, "tickets", nil, nil)

	const total = 200
	var (
		mu   sync.Mutex
		seen = map[int]bool{}
		wg   sync.WaitGroup
	)
	for range total {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := create(app, c, "c")
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
				return
			}
			seen[r.GetInt("number")] = true
		}()
	}
	wg.Wait()
	for i := 1; i <= total; i++ {
		if !seen[i] {
			t.Fatalf("missing number %d (%d distinct)", i, len(seen))
		}
	}
}
