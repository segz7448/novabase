package pair

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/cdc"
	"github.com/segz7448/novabase/plugins/instancesync/internal/records"
	"github.com/segz7448/novabase/tests"
)

func TestExternalWritersRetryAndConvergeInTwoDatabases(t *testing.T) {
	const id = "111111111111111"
	const cid = "sync_collection"
	const leftID = "replica-phone-001"
	const rightID = "replica-server-001"
	const leftEpoch = "replica-phone-epoch-001"
	const rightEpoch = "replica-server-epoch-001"
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	create := func() *tests.TestApp {
		a, err := tests.NewTestApp()
		check(err)
		t.Cleanup(a.Cleanup)
		check(cdc.Register(a, cdc.Config{Collections: "syncnotes"}))
		check(a.Bootstrap())
		c := core.NewBaseCollection("syncnotes")
		c.Id = cid
		c.Fields.Add(&core.TextField{Name: "title"}, &core.TextField{Name: "body"})
		check(a.Save(c))
		check(Install(a))
		return a
	}
	left, right := create(), create()
	exec := func(a core.App, q string) { t.Helper(); _, err := a.DB().NewQuery(q).Execute(); check(err) }
	exec(left, `INSERT INTO syncnotes(id,title,body) VALUES('111111111111111','original title','original body')`)
	changes, err := cdc.Read(left, 0, 10, cid)
	check(err)
	if len(changes) != 1 {
		t.Fatal(changes)
	}
	scope := map[string]Projection{cid: {Schema: changes[0].Schema, Fields: map[string]bool{"title": true, "body": true}}}
	a, b := Pair{leftID, leftEpoch, 0, rightID, rightEpoch, scope, "", nil, false, nil}, Pair{rightID, rightEpoch, 1, leftID, leftEpoch, scope, "", nil, false, nil}
	check(a.Enroll(left, 0))
	check(b.Enroll(right, 0))
	project := func(tx core.App, r records.Record) error {
		// The SQL shape in the fixture is fixed. Production projection needs
		// collection validation and side-effect policy; that is not tested here.
		if !r.Exists() {
			_, err := tx.DB().NewQuery("DELETE FROM syncnotes WHERE id={:id}").Bind(dbx.Params{"id": r.ID}).Execute()
			return err
		}
		vals, _ := r.Projection()
		var title, body string
		if err := json.Unmarshal(vals["title"], &title); err != nil {
			return err
		}
		if err := json.Unmarshal(vals["body"], &body); err != nil {
			return err
		}
		_, err := tx.DB().NewQuery(`INSERT INTO syncnotes(id,title,body) VALUES({:id},{:t},{:b}) ON CONFLICT(id) DO UPDATE SET title=excluded.title,body=excluded.body`).Bind(dbx.Params{"id": r.ID, "t": title, "b": body}).Execute()
		return err
	}
	next := func(p Pair, db core.App) Window {
		t.Helper()
		check(p.Stage(db))
		w, err := Next(db)
		check(err)
		if w == nil {
			t.Fatal("no staged window")
		}
		return *w
	}
	transfer := func(p Pair, from, to core.App, w Window) {
		t.Helper()
		if replay, err := p.Apply(to, w, project); replay || err != nil {
			t.Fatal(replay, err)
		}
		check(Acknowledge(from, w.Head))
	}
	initial := next(a, left)
	broken := errors.New("application failed mid-window")
	if _, err := b.Apply(right, initial, func(tx core.App, r records.Record) error {
		if err := project(tx, r); err != nil {
			return err
		}
		return broken
	}); !errors.Is(err, broken) {
		t.Fatal(err)
	}
	var n int
	check(right.DB().NewQuery(`SELECT count(*) FROM syncnotes`).Row(&n))
	if n != 0 {
		t.Fatal("partial apply", n)
	}
	if replay, err := b.Apply(right, initial, project); replay || err != nil {
		t.Fatal(replay, err)
	}
	check(right.ResetBootstrapState())
	check(right.Bootstrap())
	if replay, err := b.Apply(right, initial, project); !replay || err != nil {
		t.Fatal(replay, err)
	}
	check(Acknowledge(left, initial.Head))
	// Disconnect both instances, then write different fields of the same row.
	exec(left, `UPDATE syncnotes SET title='phone'`)
	exec(right, `UPDATE syncnotes SET body='server'`)
	wa, wb := next(a, left), next(b, right)
	transfer(b, left, right, wa)
	transfer(a, right, left, wb)
	for _, db := range []core.App{left, right} {
		var title, body string
		check(db.DB().NewQuery(`SELECT title,body FROM syncnotes`).Row(&title, &body))
		if title != "phone" || body != "server" {
			t.Fatal(title, body)
		}
		got, err := records.Load(db, cid, id)
		check(err)
		_, conflict := got.Projection()
		if conflict {
			t.Fatal("disjoint edits were treated as conflicts")
		}
	}
	// Both directions consumed remote effects, then stop rather than echoing.
	for i, p := range []Pair{a, b} {
		db := []core.App{left, right}[i]
		check(p.Stage(db))
		w, err := Next(db)
		check(err)
		if w != nil {
			t.Fatal("peer write echoed")
		}
	}
}

// A burst larger than one window must not strand the pair: staging early keeps
// every window inside the limits without waiting for a delivery retry.
func TestStageUnderPressureKeepsBacklogDeliverable(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	app, err := tests.NewTestApp()
	check(err)
	t.Cleanup(app.Cleanup)
	check(cdc.Register(app, cdc.Config{Collections: "syncnotes"}))
	check(app.Bootstrap())
	c := core.NewBaseCollection("syncnotes")
	c.Id = "sync_collection"
	c.Fields.Add(&core.TextField{Name: "body"})
	check(app.Save(c))
	check(Install(app))
	insert := func(from, count, size int) {
		t.Helper()
		_, err := app.DB().NewQuery(`WITH RECURSIVE n(i) AS (SELECT {:a} UNION ALL SELECT i+1 FROM n WHERE i+1<{:b})
			INSERT INTO syncnotes(id,body) SELECT printf('%015d',i), printf('%.*c',{:s},'x') FROM n`).
			Bind(dbx.Params{"a": from, "b": from + count, "s": size}).Execute()
		check(err)
	}
	insert(0, 1, 10)
	changes, err := cdc.Read(app, 0, 10, c.Id)
	check(err)
	if len(changes) != 1 {
		t.Fatal(changes)
	}
	p := Pair{"replica-phone-001", "replica-phone-epoch-001", 0, "replica-server-001", "replica-server-epoch-001",
		map[string]Projection{c.Id: {Schema: changes[0].Schema, Fields: map[string]bool{"body": true}}}, "", nil, false, nil}
	check(p.Stage(app))
	staged := func() (n int) {
		t.Helper()
		check(app.DB().NewQuery(`SELECT count(*) FROM _nb_instance_outbox`).Row(&n))
		return n
	}
	insert(1, 100, 10)
	check(p.StageUnderPressure(app))
	if staged() != 1 {
		t.Fatal("staged below the threshold", staged())
	}
	// Three bursts of about 7 MiB are more than one 16 MiB window.
	for i := 0; i < 3; i++ {
		insert(1000+i*1000, 900, 8000)
		check(p.StageUnderPressure(app))
	}
	rows, size, err := cdc.ConsumerBacklog(app, consumer)
	check(err)
	if staged() != 4 || rows != 0 || size != 0 {
		t.Fatal(staged(), rows, size)
	}
}

func TestHubRelayAndReceiptCommitTogether(t *testing.T) {
	const cid = "hub_collection"
	const id = "111111111111111"
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var members = []Member{
		{Node: "hub-node-0000000", Epoch: "hub-epoch-0000000"},
		{Node: "hub-node-0000001", Epoch: "hub-epoch-0000001"},
		{Node: "hub-node-0000002", Epoch: "hub-epoch-0000002"},
	}
	newNode := func(slot uint8) (*tests.TestApp, Pair) {
		t.Helper()
		a, err := tests.NewTestApp()
		check(err)
		t.Cleanup(a.Cleanup)
		check(cdc.Register(a, cdc.Config{Collections: "hubnotes"}))
		check(a.Bootstrap())
		c := core.NewBaseCollection("hubnotes")
		c.Id = cid
		c.Fields.Add(&core.TextField{Name: "title"})
		check(a.Save(c))
		schema, err := cdc.SchemaID(a, c)
		check(err)
		p := Pair{LocalID: members[slot].Node, Epoch: members[slot].Epoch, Slot: slot,
			Members: members, Scope: map[string]Projection{cid: {Schema: schema, Fields: map[string]bool{"title": true}}}}
		check(Install(a))
		check(p.Enroll(a, 0))
		return a, p
	}
	hub, h := newNode(0)
	spoke, s := newNode(1)
	c, err := spoke.FindCollectionByNameOrId(cid)
	check(err)
	r := core.NewRecord(c)
	r.Id = id
	r.Set("title", "spoke edit")
	check(spoke.Save(r))
	check(s.StagePending(spoke))
	w, err := Next(spoke)
	check(err)
	if w == nil {
		t.Fatal("no spoke window")
	}
	injected := errors.New("projection interrupted")
	project := func(tx core.App, r records.Record) error { return h.Project(t.Context(), tx, r) }
	_, err = h.Apply(hub, *w, func(tx core.App, r records.Record) error {
		if err := project(tx, r); err != nil {
			return err
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatalf("expected injected rollback, got %v", err)
	}
	queued, err := NextFor(hub, 2)
	check(err)
	if queued != nil {
		t.Fatal("rolled-back window was queued for relay")
	}
	if _, err := hub.FindRecordById(cid, id); err == nil {
		t.Fatal("rolled-back projection survived")
	}
	replay, err := h.Apply(hub, *w, project)
	check(err)
	if replay {
		t.Fatal("rolled-back window advanced the receipt")
	}
	// Pretend the acknowledgment vanished after commit, then restart and retry.
	check(hub.ResetBootstrapState())
	check(hub.Bootstrap())
	replay, err = h.Apply(hub, *w, project)
	check(err)
	if !replay {
		t.Fatal("committed window was applied twice")
	}
	first, err := NextFor(hub, 1)
	check(err)
	if first == nil || first.Head != 1 {
		t.Fatal("relay missing on first link")
	}
	check(AcknowledgeFor(hub, 1, first.Head))
	fast, err := NextFor(hub, 1)
	check(err)
	lagged, err := NextFor(hub, 2)
	check(err)
	if fast != nil || lagged == nil || lagged.Head != first.Head {
		t.Fatal("replay duplicated relay or first link dropped second link's window")
	}
	check(AcknowledgeFor(hub, 2, lagged.Head))
	var left int
	check(hub.DB().NewQuery(`SELECT count(*) FROM _nb_instance_outbox`).Row(&left))
	if left != 0 {
		t.Fatal("all links acknowledged but relay was not pruned")
	}
}
