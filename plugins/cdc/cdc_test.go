package cdc_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/cdc"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"github.com/segz7448/novabase/tests"
)

func newApp(t *testing.T, spec string) *tests.TestApp {
	t.Helper()
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	if err := cdc.Register(app, cdc.Config{Collections: spec}); err != nil {
		t.Fatal(err)
	}
	// the test app is already bootstrapped: run the setup through a new bootstrap
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	return app
}

func notes(t *testing.T, app core.App) *core.Collection {
	t.Helper()
	c := core.NewBaseCollection("notes")
	c.Fields.Add(&core.TextField{Name: "title"}, &core.NumberField{Name: "score"}, &core.JSONField{Name: "meta"}, &core.BoolField{Name: "done"})
	if err := app.Save(c); err != nil {
		t.Fatal(err)
	}
	return c
}

func read(t *testing.T, app core.App, after int64) []cdc.Change {
	t.Helper()
	out, err := cdc.Read(app, after, 1000, "")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func values(t *testing.T, c cdc.Change) map[string]any {
	t.Helper()
	v, err := c.Values()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func exec(t *testing.T, app core.App, q string) {
	t.Helper()
	if _, err := app.DB().NewQuery(q).Execute(); err != nil {
		t.Fatal(err)
	}
}

func TestCapturesEveryWritePath(t *testing.T) {
	app := newApp(t, "*")
	c := notes(t, app)

	r := core.NewRecord(c)
	r.Set("title", `quo"te 'x' é`)
	r.Set("score", 0.1234567890123456789)
	r.Set("meta", `{"a":[1,2]}`)
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	r.Set("title", "second")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	if err := app.Delete(r); err != nil {
		t.Fatal(err)
	}
	exec(t, app, "INSERT INTO notes(id,title) VALUES('rawsqlrecord001','raw')")
	exec(t, app, "UPDATE notes SET title='RAW' WHERE id='rawsqlrecord001'") // case only change
	exec(t, app, "UPDATE notes SET title='RAW' WHERE id='rawsqlrecord001'") // no change
	exec(t, app, "DELETE FROM notes")

	got := read(t, app, 0)
	want := []string{"insert", "update", "delete", "insert", "update", "delete"}
	if len(got) != len(want) {
		t.Fatalf("want %d changes, got %d: %+v", len(want), len(got), got)
	}
	for i, ch := range got {
		if ch.Op != want[i] || ch.CollectionID != c.Id || ch.Origin != "" || ch.At <= 0 || ch.Seq <= 0 {
			t.Fatalf("change %d: %+v", i, ch)
		}
		if i > 0 && ch.Seq <= got[i-1].Seq {
			t.Fatal("sequence not increasing")
		}
	}
	first := values(t, got[0])
	if first["title"] != `quo"te 'x' é` || first["meta"] != `{"a":[1,2]}` {
		t.Fatalf("insert values: %v", first)
	}
	if n, ok := first["score"].(interface{ Float64() (float64, error) }); !ok {
		t.Fatalf("score type %T", first["score"])
	} else if f, _ := n.Float64(); f != 0.1234567890123456789 {
		t.Fatalf("float precision lost: %v", n)
	}
	upd := values(t, got[1])
	if upd["title"] != "second" {
		t.Fatalf("update values: %v", upd)
	}
	if _, ok := upd["score"]; ok {
		t.Fatalf("unchanged column in update: %v", upd)
	}
	if values(t, got[4])["title"] != "RAW" {
		t.Fatalf("case only update missed: %v", got[4])
	}
}

func TestRollbackLeavesNothing(t *testing.T) {
	app := newApp(t, "*")
	c := notes(t, app)
	boom := errors.New("boom")
	err := app.RunInTransaction(func(tx core.App) error {
		r := core.NewRecord(c)
		r.Set("title", "x")
		if err := tx.Save(r); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if got := read(t, app, 0); len(got) != 0 {
		t.Fatalf("rolled back write was captured: %+v", got)
	}
}

func TestSchemaChangesKeepCapture(t *testing.T) {
	app := newApp(t, "*")
	c := notes(t, app)

	// add, rename and remove columns, then rename the collection
	c.Fields.Add(&core.TextField{Name: "extra"})
	c.Fields.GetByName("title").SetName("headline")
	c.Fields.RemoveByName("score")
	if err := app.Save(c); err != nil {
		t.Fatal(err)
	}
	c.Name = "articles"
	if err := app.Save(c); err != nil {
		t.Fatal(err)
	}
	// single <-> multiple rewrites the column
	c.Fields.Add(&core.SelectField{Name: "tags", Values: []string{"a", "b"}, MaxSelect: 1})
	if err := app.Save(c); err != nil {
		t.Fatal(err)
	}
	c.Fields.GetByName("tags").(*core.SelectField).MaxSelect = 2
	if err := app.Save(c); err != nil {
		t.Fatal(err)
	}

	r := core.NewRecord(c)
	r.Set("headline", "h")
	r.Set("extra", "e")
	r.Set("tags", []string{"a", "b"})
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	got := read(t, app, 0)
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	v := values(t, got[0])
	if v["headline"] != "h" || v["extra"] != "e" || v["tags"] != `["a","b"]` {
		t.Fatalf("values %v", v)
	}
	if _, ok := v["score"]; ok {
		t.Fatalf("removed column still captured: %v", v)
	}
	if err := app.Delete(c); err != nil {
		t.Fatal(err)
	}
}

func TestSelectionPersistsAndTurnsOff(t *testing.T) {
	app := newApp(t, "*")
	c := notes(t, app)

	other := core.NewBaseCollection("other")
	if err := app.Save(other); err != nil {
		t.Fatal(err)
	}
	restart := func(spec string) {
		t.Helper()
		// same database, fresh plugin configuration
		fresh := core.NewBaseApp(core.BaseAppConfig{DataDir: app.DataDir()})
		if err := cdc.Register(fresh, cdc.Config{Collections: spec}); err != nil {
			t.Fatal(err)
		}
		if err := fresh.Bootstrap(); err != nil {
			t.Fatal(err)
		}
		if err := fresh.ResetBootstrapState(); err != nil {
			t.Fatal(err)
		}
	}
	add := func(table, id string) {
		exec(t, app, "INSERT INTO "+table+"(id) VALUES('"+id+"')")
	}

	restart("notes")
	add("notes", "aaaaaaaaaaaaaaa")
	add("other", "bbbbbbbbbbbbbbb")
	if got := read(t, app, 0); len(got) != 1 || got[0].CollectionID != c.Id {
		t.Fatalf("list selection: %+v", got)
	}
	restart("") // no variable keeps the saved selection
	add("notes", "ccccccccccccccc")
	if got := read(t, app, 0); len(got) != 2 {
		t.Fatalf("selection lost on restart: %+v", got)
	}
	restart("off")
	add("notes", "ddddddddddddddd")
	if got := read(t, app, 0); len(got) != 2 {
		t.Fatalf("off still captures: %+v", got)
	}
}

func TestOriginConsumeAndPrune(t *testing.T) {
	app := newApp(t, "*")
	c := notes(t, app)

	err := cdc.WithOrigin(app, "peer1", func(tx core.App) error {
		r := core.NewRecord(c)
		r.Set("title", "remote")
		return tx.Save(r)
	})
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(c)
	r.Set("title", "local")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	got := read(t, app, 0)
	if len(got) != 2 || got[0].Origin != "peer1" || got[1].Origin != "" {
		t.Fatalf("origins: %+v", got)
	}

	exec(t, app, "CREATE TABLE sink(seq INTEGER)")
	handler := func(tx core.App, changes []cdc.Change) error {
		for _, ch := range changes {
			if _, err := tx.DB().NewQuery("INSERT INTO sink VALUES({:s})").Bind(dbx.Params{"s": ch.Seq}).Execute(); err != nil {
				return err
			}
		}
		return nil
	}
	// a failed handler must not advance the cursor or keep its writes
	if _, err := cdc.Consume(app, "t", 1, func(tx core.App, changes []cdc.Change) error {
		if err := handler(tx, changes); err != nil {
			return err
		}
		return errors.New("fail")
	}); err == nil {
		t.Fatal("expected error")
	}
	if n, err := cdc.Consume(app, "t", 1, handler); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	// pruning stops at the slowest consumer
	if err := cdc.Prune(app, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if left := read(t, app, 0); len(left) != 1 || left[0].Seq != got[1].Seq {
		t.Fatalf("prune: %+v", left)
	}
	if p, _ := cdc.Pruned(app); p != got[0].Seq {
		t.Fatal("pruned mark", p)
	}
	var sunk int
	if err := app.DB().NewQuery("SELECT count(*) FROM sink").Row(&sunk); err != nil || sunk != 1 {
		t.Fatal(sunk, err)
	}
	if head, _ := cdc.Head(app); head != got[1].Seq {
		t.Fatal("head", head)
	}
}

func TestPendingNameAndFieldProtectionScrub(t *testing.T) {
	t.Setenv("NB_CRYPT_KEY", "0123456789012345678901234567890123456789012345678901234567890123")
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	fieldcrypt.Register(app)
	if err := cdc.Register(app, cdc.Config{Collections: "notes"}); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	// "notes" did not exist when capture was configured
	c := notes(t, app)
	c.Name = "renamed"
	if err := app.Save(c); err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(c)
	r.Set("title", "very-secret-value")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	if got := read(t, app, 0); len(got) != 1 {
		t.Fatalf("pending collection not captured after rename: %+v", got)
	}
	if err := fieldcrypt.EnrollRequired(app, "renamed", "title"); err != nil {
		t.Fatal(err)
	}
	r2 := core.NewRecord(c)
	r2.Set("title", "very-secret-two")
	if err := app.Save(r2); err != nil {
		t.Fatal(err)
	}
	got := read(t, app, 0)
	if len(got) != 3 {
		t.Fatalf("got %+v", got)
	}
	for _, ch := range got {
		if strings.Contains(ch.Data, "very-secret") {
			t.Fatalf("plaintext left in the change log: %s", ch.Data)
		}
	}
}

// Concurrent writers must produce exactly one change per committed write, in order.
func TestConcurrentWriters(t *testing.T) {
	app := newApp(t, "*")
	c := notes(t, app)
	var wg sync.WaitGroup
	errs := make(chan error, 400)
	for w := 0; w < 20; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				r := core.NewRecord(c)
				r.Set("title", "x")
				if err := app.Save(r); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	got := read(t, app, 0)
	seen := map[string]bool{}
	for _, ch := range got {
		seen[ch.RecordID] = true
	}
	if len(got) != 400 || len(seen) != 400 {
		t.Fatal(len(got), len(seen))
	}
}

func TestReadPageRetentionAndClockMovesBackward(t *testing.T) {
	app := newApp(t, "*")
	c := notes(t, app)
	for range 3 {
		r := core.NewRecord(c)
		if err := app.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	first, head, err := cdc.ReadPage(app, 0, 0, 1, c.Id)
	if err != nil || len(first) != 1 || first[0].Seq != 1 || head != 3 {
		t.Fatal(first, head, err)
	}
	exec(t, app, "UPDATE _nb_changes SET at=10 WHERE seq!=2")
	exec(t, app, "UPDATE _nb_changes SET at=50 WHERE seq=2")
	if err := cdc.Prune(app, time.UnixMilli(25)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cdc.ReadPage(app, 0, head, 1, c.Id); !errors.Is(err, cdc.ErrCursorExpired) {
		t.Fatal(err)
	}
	remaining, _, err := cdc.ReadPage(app, first[0].Seq, head, 5, c.Id)
	if err != nil || len(remaining) != 2 || remaining[0].Seq != 2 || remaining[1].Seq != 3 {
		t.Fatal(remaining, err)
	}
	if _, _, err := cdc.ReadPage(app, head+1, 0, 1, c.Id); !errors.Is(err, cdc.ErrCursorAhead) {
		t.Fatal(err)
	}
	if n, err := cdc.Consume(app, "new-reader", 1, func(core.App, []cdc.Change) error { t.Error("incomplete feed delivered"); return nil }); n != 0 || !errors.Is(err, cdc.ErrCursorExpired) {
		t.Fatal(n, err)
	}
}

func TestConsumeWindowCannotSplitOneLargeSourceTransaction(t *testing.T) {
	app := newApp(t, "*")
	_ = notes(t, app)
	if err := app.RunInTransaction(func(tx core.App) error {
		_, err := tx.DB().NewQuery(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<1001) INSERT INTO notes(id,title) SELECT printf('%015d',i),'window' FROM n`).Execute()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cb := func(_ core.App, after, head int64, ch []cdc.Change) error {
		if after != 0 || head != 1001 || len(ch) != 1001 {
			t.Fatal(after, head, len(ch))
		}
		return nil
	}
	if err := cdc.ConsumeWindow(app, "range", 1000, 1<<20, func(core.App, int64, int64, []cdc.Change) error { t.Error("partial window delivered"); return nil }); err == nil {
		t.Fatal("short limit accepted")
	}
	if err := cdc.ConsumeWindow(app, "range", 2000, 1<<20, cb); err != nil {
		t.Fatal(err)
	}
	if err := cdc.ConsumeWindow(app, "range", 2000, 1<<20, func(core.App, int64, int64, []cdc.Change) error { t.Error("window replayed"); return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestBeforeImagesAreOptIn(t *testing.T) {
	app := newApp(t, "*")
	c := notes(t, app)
	trigger := func() (sql string) {
		if err := app.DB().NewQuery("SELECT group_concat(sql, char(10)) FROM sqlite_master WHERE type='trigger' AND name LIKE '_nb_cdc_%'").Row(&sql); err != nil {
			t.Fatal(err)
		}
		return sql
	}
	if strings.Contains(trigger(), "old_data") {
		t.Fatal("before-images must not be on by default")
	}
	r := core.NewRecord(c)
	r.Set("title", "one")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	r.Set("title", "two")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	for _, ch := range read(t, app, 0) {
		if ch.Before != "" {
			t.Fatalf("unexpected before-image: %+v", ch)
		}
	}
}

func TestBeforeImages(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	if err := cdc.Register(app, cdc.Config{Collections: "*", Before: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	c := notes(t, app)
	r := core.NewRecord(c)
	r.Set("title", "one")
	r.Set("score", 1)
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	r.Set("title", "two")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	// raw SQL is captured too, and so is a changed primary key
	exec(t, app, "UPDATE notes SET score=7")
	exec(t, app, "UPDATE notes SET id='movedid00000001'")
	exec(t, app, "DELETE FROM notes")

	got := read(t, app, 0)
	var ops []string
	for _, ch := range got {
		ops = append(ops, ch.Op)
	}
	if strings.Join(ops, ",") != "insert,update,update,delete,insert,delete" {
		t.Fatalf("ops %v", ops)
	}
	before := func(i int) map[string]any {
		v, err := got[i].BeforeValues()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if got[0].Before != "" || got[4].Before != "" {
		t.Fatal("inserts have no previous values")
	}
	if v := before(1); v["title"] != "one" || len(v) != 1 {
		t.Fatalf("update before-image holds the changed columns only: %v", v)
	}
	if v := before(2); fmt.Sprint(v["score"]) != "1" || len(v) != 1 {
		t.Fatalf("raw update: %v", v)
	}
	if v := before(3); v["title"] != "two" || v["id"] != r.Id {
		t.Fatalf("moved id: %v", v)
	}
	if v := before(5); v["title"] != "two" || fmt.Sprint(v["score"]) != "7" {
		t.Fatalf("delete before-image holds the row: %v", v)
	}
	page, _, err := cdc.ReadPage(app, 0, 0, 100, "")
	if err != nil || len(page) != 6 || page[5].Before != got[5].Before {
		t.Fatalf("page: %v %v", err, page)
	}
}

func TestBeforeImagesNeverKeepNewlyProtectedPlaintext(t *testing.T) {
	t.Setenv("NB_CRYPT_KEY", "0123456789012345678901234567890123456789012345678901234567890123")
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	fieldcrypt.Register(app)
	if err := cdc.Register(app, cdc.Config{Collections: "*", Before: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	c := notes(t, app)
	r := core.NewRecord(c)
	r.Set("title", "very-secret-value")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	r.Set("title", "very-secret-two")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	if err := fieldcrypt.EnrollRequired(app, "notes", "title"); err != nil {
		t.Fatal(err)
	}
	for _, ch := range read(t, app, 0) {
		if strings.Contains(ch.Data+ch.Before, "very-secret") {
			t.Fatalf("plaintext left in the change log: %s %s", ch.Data, ch.Before)
		}
	}
}
