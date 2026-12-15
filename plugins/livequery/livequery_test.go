package livequery

import (
	"encoding/json"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/subscriptions"
)

type fixture struct {
	app *novabase.NovaBase
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })

	col := core.NewCollection("base", "orders")
	col.Fields.Add(
		&core.TextField{Name: "status"},
		&core.TextField{Name: "owner"},
		&core.NumberField{Name: "total"},
	)
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	return &fixture{app: app}
}

func addOrder(t *testing.T, f *fixture, status, owner string, total float64) *core.Record {
	t.Helper()
	col, _ := f.app.FindCollectionByNameOrId("orders")
	r := core.NewRecord(col)
	r.Set("status", status)
	r.Set("owner", owner)
	r.Set("total", total)
	if err := f.app.Save(r); err != nil {
		t.Fatal(err)
	}
	return r
}

type event struct {
	Action string         `json:"action"`
	Record map[string]any `json:"record"`
}

// watcher collects events from a subscribed realtime client in the
// background: the client channel is unbuffered, exactly like a live SSE
// connection, so a concurrent reader must exist.
type watcher struct {
	client *subscriptions.DefaultClient
	mu     sync.Mutex
	events []event
}

func watch(f *fixture, collection, filter string, auth *core.Record) *watcher {
	topic := TopicPrefix + collection
	if filter != "" {
		topic += "?filter=" + url.QueryEscape(filter)
	}
	c := subscriptions.NewDefaultClient()
	if auth != nil {
		c.Set(apis.RealtimeClientAuthKey, auth)
	}
	c.Subscribe(topic)
	f.app.SubscriptionsBroker().Register(c)
	w := &watcher{client: c}
	go func() {
		for m := range c.Channel() {
			var ev event
			if json.Unmarshal(m.Data, &ev) == nil {
				w.mu.Lock()
				w.events = append(w.events, ev)
				w.mu.Unlock()
			}
		}
	}()
	return w
}

// next waits for the next unseen event.
func (w *watcher) next(t *testing.T) event {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	seen := 0
	for time.Now().Before(deadline) {
		w.mu.Lock()
		if len(w.events) > 0 {
			ev := w.events[0]
			w.events = w.events[1:]
			w.mu.Unlock()
			return ev
		}
		w.mu.Unlock()
		seen++
		time.Sleep(10 * time.Millisecond)
	}
	_ = seen
	t.Fatal("no live event")
	return event{}
}

// none asserts no event arrives within a short window.
func (w *watcher) none(t *testing.T) {
	t.Helper()
	time.Sleep(200 * time.Millisecond)
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.events) != 0 {
		t.Fatalf("unexpected event: %+v", w.events[0])
	}
}

func TestCreateMatchesFilter(t *testing.T) {
	f := setup(t)
	supers, _ := f.app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	su := core.NewRecord(supers)
	su.Set("email", "live-admin@b.test")
	su.SetPassword("password123456")
	if err := f.app.Save(su); err != nil {
		t.Fatal(err)
	}
	c := watch(f, "orders", "status='pending'", su)

	matching := addOrder(t, f, "pending", "ann", 10)
	ev := c.next(t)
	if ev.Action != "create" || ev.Record["id"] != matching.Id {
		t.Fatalf("event: %+v", ev)
	}
	// non-matching record produces nothing
	addOrder(t, f, "done", "ann", 10)
	c.none(t)
}

func TestUpdateLeavingAndEntering(t *testing.T) {
	f := setup(t)
	supers, _ := f.app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	su := core.NewRecord(supers)
	su.Set("email", "live-admin2@b.test")
	su.SetPassword("password123456")
	if err := f.app.Save(su); err != nil {
		t.Fatal(err)
	}
	c := watch(f, "orders", "status='pending'", su)

	rec := addOrder(t, f, "pending", "ann", 10)
	c.next(t) // create

	// update within the filter
	rec.Set("total", 99)
	if err := f.app.Save(rec); err != nil {
		t.Fatal(err)
	}
	ev := c.next(t)
	if ev.Action != "update" {
		t.Fatalf("in-filter update: %+v", ev)
	}

	// update that leaves the filter tells the client to drop it
	rec.Set("status", "done")
	if err := f.app.Save(rec); err != nil {
		t.Fatal(err)
	}
	ev = c.next(t)
	if ev.Action != "delete" || ev.Record["id"] != rec.Id {
		t.Fatalf("leaving filter: %+v", ev)
	}

	// update that enters the filter arrives as an upsert
	rec.Set("status", "pending")
	if err := f.app.Save(rec); err != nil {
		t.Fatal(err)
	}
	ev = c.next(t)
	if ev.Action != "update" {
		t.Fatalf("entering filter: %+v", ev)
	}
}

func TestDeleteNotifies(t *testing.T) {
	f := setup(t)
	supers, _ := f.app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	su := core.NewRecord(supers)
	su.Set("email", "live-admin3@b.test")
	su.SetPassword("password123456")
	if err := f.app.Save(su); err != nil {
		t.Fatal(err)
	}
	c := watch(f, "orders", "status='pending'", su)
	rec := addOrder(t, f, "pending", "ann", 10)
	c.next(t) // create
	if err := f.app.Delete(rec); err != nil {
		t.Fatal(err)
	}
	ev := c.next(t)
	if ev.Action != "delete" || ev.Record["id"] != rec.Id {
		t.Fatalf("delete: %+v", ev)
	}
}

func TestListRuleIsolation(t *testing.T) {
	f := setup(t)
	// users only see their own orders
	col, _ := f.app.FindCollectionByNameOrId("orders")
	rule := "owner = @request.auth.id"
	col.ListRule = &rule
	if err := f.app.Save(col); err != nil {
		t.Fatal(err)
	}
	users, _ := f.app.FindCollectionByNameOrId("users")
	ann := core.NewRecord(users)
	ann.Set("email", "live-ann@b.test")
	ann.SetPassword("password123456")
	if err := f.app.Save(ann); err != nil {
		t.Fatal(err)
	}
	bob := core.NewRecord(users)
	bob.Set("email", "live-bob@b.test")
	bob.SetPassword("password123456")
	if err := f.app.Save(bob); err != nil {
		t.Fatal(err)
	}

	c := watch(f, "orders", "", ann)
	// ann's order reaches her
	order := addOrder(t, f, "pending", ann.Id, 1)
	c.next(t)
	// Changes to another account's orders are not part of this result set.
	other := addOrder(t, f, "pending", bob.Id, 1)
	other.Set("total", 2)
	if err := f.app.Save(other); err != nil {
		t.Fatal(err)
	}
	c.none(t)
	// A previously visible row leaving the list gets an id-only removal.
	order.Set("owner", bob.Id)
	if err := f.app.Save(order); err != nil {
		t.Fatal(err)
	}
	removal := c.next(t)
	if removal.Action != "delete" || removal.Record["id"] != order.Id || len(removal.Record) != 1 {
		t.Fatalf("expected id-only removal, got %+v", removal)
	}
	// A later change to the same now-inaccessible row emits nothing.
	order.Set("total", 3)
	if err := f.app.Save(order); err != nil {
		t.Fatal(err)
	}
	c.none(t)
}

func TestParseTopic(t *testing.T) {
	if _, ok := parseTopic("other/topic"); ok {
		t.Fatal("accepted foreign topic")
	}
	if _, ok := parseTopic(TopicPrefix + "orders?filter=" + url.QueryEscape(string(make([]byte, maxFilter+1)))); ok {
		t.Fatal("accepted oversized filter")
	}
	tp, ok := parseTopic(TopicPrefix + "orders?filter=" + url.QueryEscape("status='pending'"))
	if !ok || tp.collection != "orders" || tp.filter != "status='pending'" {
		t.Fatalf("parse: %+v %v", tp, ok)
	}
	if _, ok := parseTopic(TopicPrefix + "orders?filter=%zz"); ok {
		t.Fatal("accepted bad query")
	}
}

func TestFilterValidation(t *testing.T) {
	f := setup(t)
	supers, _ := f.app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	su := core.NewRecord(supers)
	su.Set("email", "live-admin4@b.test")
	su.SetPassword("password123456")
	if err := f.app.Save(su); err != nil {
		t.Fatal(err)
	}
	col, _ := f.app.FindCollectionByNameOrId("orders")
	if _, err := matchQuery(f.app, col, su, "status='pending'", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := matchQuery(f.app, col, su, "nope='x'", ""); err == nil {
		t.Fatal("accepted unknown field")
	}
	if _, err := matchQuery(f.app, col, su, "(((", ""); err == nil {
		t.Fatal("accepted broken filter")
	}
}

func TestMatchQueryHonorsLockedCollection(t *testing.T) {
	f := setup(t)
	col, err := f.app.FindCollectionByNameOrId("orders")
	if err != nil {
		t.Fatal(err)
	}
	users, err := f.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	auth := core.NewRecord(users)
	if _, err := matchQuery(f.app, col, auth, "", ""); err == nil {
		t.Fatal("expected locked lists to be unavailable")
	}
}
