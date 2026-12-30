package livetotals

import (
	"testing"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
	"github.com/segz7448/novabase/tools/subscriptions"
)

// A total computed before the subscriber's auth record changed must not be
// delivered afterwards.
func TestStaleIdentityTotalIsDropped(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	if err := Register(app, "sales.*"); err != nil {
		t.Fatal(err)
	}
	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	before, after := core.NewRecord(users), core.NewRecord(users)
	name := TopicPrefix + "sales"
	client := subscriptions.NewDefaultClient()
	client.Subscribe(name)

	send := func(computedFor *core.Record) bool {
		delivered := false
		event := &core.RealtimeMessageEvent{RequestEvent: &core.RequestEvent{App: app}}
		event.Client = client
		event.Message = &subscriptions.Message{Name: name, Guard: deliveryGuard{client.Id(), computedFor}}
		if err := app.OnRealtimeMessageSend().Trigger(event, func(*core.RealtimeMessageEvent) error {
			delivered = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return delivered
	}

	client.Set(apis.RealtimeClientAuthKey, before)
	if !send(before) {
		t.Fatal("current total was not delivered")
	}
	client.Set(apis.RealtimeClientAuthKey, after)
	client.Set(lastKeyPrefix+name, "queued")
	if send(before) {
		t.Fatal("total computed for the old identity was delivered")
	}
	if client.Get(lastKeyPrefix+name) != nil {
		t.Fatal("dropped total is still recorded as sent")
	}
	client.Unset(apis.RealtimeClientAuthKey)
	if send(after) {
		t.Fatal("signed-out client received a total")
	}
}
