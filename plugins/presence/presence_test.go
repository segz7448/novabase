package presence

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/subscriptions"
)

func TestSyncBroadcastsJoinAndLeave(t *testing.T) {
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })

	users, _ := app.FindCollectionByNameOrId("users")
	u := core.NewRecord(users)
	u.Set("email", "a@b.test")
	u.Set("name", "Ann")
	u.SetPassword("password123456")
	if err := app.Save(u); err != nil {
		t.Fatal(err)
	}

	p := &plugin{app: app, known: map[string]map[key]*User{}}

	watcher := subscriptions.NewDefaultClient()
	watcher.Subscribe(Topic)
	superusers, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	watcher.Set(apis.RealtimeClientAuthKey, core.NewRecord(superusers))
	app.SubscriptionsBroker().Register(watcher)

	p.known[""] = p.snapshot(nil, app.SubscriptionsBroker().Clients(), nil) // prime the observer
	next := func() Event {
		select {
		case m := <-watcher.Channel():
			var ev Event
			_ = json.Unmarshal(m.Data, &ev)
			return ev
		case <-time.After(time.Second):
			t.Fatal("no presence event")
			return Event{}
		}
	}

	c1 := subscriptions.NewDefaultClient()
	c1.Set(apis.RealtimeClientAuthKey, u)
	app.SubscriptionsBroker().Register(c1)
	p.sync()
	if ev := next(); ev.Type != "join" || ev.User.Name != "Ann" || ev.Online != 2 {
		t.Fatalf("bad join: %+v", ev)
	}

	// second tab of the same user is not a new join
	c2 := subscriptions.NewDefaultClient()
	c2.Set(apis.RealtimeClientAuthKey, u)
	app.SubscriptionsBroker().Register(c2)
	p.sync()
	select {
	case m := <-watcher.Channel():
		t.Fatalf("unexpected event for second connection: %s", m.Data)
	case <-time.After(50 * time.Millisecond):
	}
	if got := p.snapshot(nil, app.SubscriptionsBroker().Clients(), nil)[key{users.Id, u.Id}].Connections; got != 2 {
		t.Fatalf("expected 2 connections, got %d", got)
	}

	app.SubscriptionsBroker().Unregister(c1.Id())
	p.sync() // still online through c2
	app.SubscriptionsBroker().Unregister(c2.Id())
	p.sync()
	if ev := next(); ev.Type != "leave" || ev.Online != 1 {
		t.Fatalf("bad leave: %+v", ev)
	}
}
