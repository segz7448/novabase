package pair

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/cdc"
	"github.com/segz7448/novabase/plugins/instancesync/internal/fingerprint"
	"github.com/segz7448/novabase/plugins/instancesync/internal/records"
	"github.com/segz7448/novabase/tests"
)

func TestBaselineMatchAtomicAndNeverRepeated(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(cdc.Register(app, cdc.Config{Collections: "syncnotes"}))
	check(app.Bootstrap())
	col := core.NewBaseCollection("syncnotes")
	col.Fields.Add(&core.TextField{Name: "title"}, &core.TextField{Name: "body"})
	check(app.Save(col))
	id := "111111111111111"
	_, err = app.DB().NewQuery(`INSERT INTO syncnotes (id,title,body) VALUES ('111111111111111','baseline','local copy')`).Execute()
	check(err)
	schema, err := cdc.SchemaID(app, col)
	check(err)
	p := Pair{LocalID: "baseline-phone-001", Epoch: "baseline-phone-001-epoch", RemoteID: "baseline-server-001", RemoteEpoch: "baseline-server-001-epoch", Scope: map[string]Projection{col.Id: {Schema: schema, Fields: map[string]bool{"title": true, "body": true}}}}
	scopes, err := p.snapshotScope(app)
	check(err)
	ctx := context.Background()
	var expected fingerprint.Snapshot
	check(app.ConcurrentDB().(*dbx.DB).TransactionalContext(ctx, &sql.TxOptions{ReadOnly: true}, func(tx *dbx.Tx) error {
		var err error
		expected, err = fingerprint.Read(ctx, tx, scopes)
		return err
	}))
	if _, err := p.Baseline(ctx, app, strings.Repeat("0", 64)); err == nil {
		t.Fatal("mismatch accepted")
	}
	if app.HasTable("_nb_instance_versions") {
		t.Fatal("failed baseline left side tables")
	}
	got, err := p.Baseline(ctx, app, expected.Digest)
	check(err)
	if got != expected {
		t.Fatal(got, expected)
	}
	if _, err := p.Baseline(ctx, app, expected.Digest); err == nil {
		t.Fatal("existing baseline overwritten")
	}
	r, err := records.Load(app, col.Id, id)
	check(err)
	v, conf := r.Projection()
	if conf || string(v["title"]) != `"baseline"` {
		t.Fatal(v, conf)
	}
	check(p.Stage(app))
	w, err := Next(app)
	check(err)
	if w != nil {
		t.Fatal("baseline emitted old writes", w)
	}
	_, err = app.DB().NewQuery(`UPDATE syncnotes SET title='after baseline' WHERE id={:id}`).Bind(dbx.Params{"id": id}).Execute()
	check(err)
	check(p.Stage(app))
	w, err = Next(app)
	check(err)
	if w == nil || w.After != 0 || len(w.Records) != 1 {
		t.Fatal(w)
	}
	v, conf = w.Records[0].Projection()
	if conf || string(v["title"]) != `"after baseline"` || string(v["body"]) != `"local copy"` {
		t.Fatal(v, conf)
	}
}
