package broadcast

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/subscriptions"
)

func setup(t *testing.T) (*novabase.NovaBase, http.Handler) {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	MustRegister(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: r}); err != nil {
		t.Fatal(err)
	}
	h, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	return app, h
}

func addChannel(t *testing.T, app core.App, name string, keep int, private bool) {
	t.Helper()
	col, err := app.FindCollectionByNameOrId(ChannelsCollection)
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(col)
	r.Set("name", name)
	r.Set("history", keep)
	r.Set("subscribe_superuser_only", private)
	r.Set("publish_superuser_only", private)
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
}

func request(t *testing.T, h http.Handler, method, path, body string, expected int, dst any) {
	t.Helper()
	r := httptest.NewRequest(method, "/api/novabase/broadcast/"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != expected {
		t.Fatalf("%s %s: got %d (%s), want %d", method, path, w.Code, w.Body, expected)
	}
	if dst != nil {
		if err := json.Unmarshal(w.Body.Bytes(), dst); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBroadcastRecovery(t *testing.T) {
	app, h := setup(t)
	addChannel(t, app, "room", 3, false)
	addChannel(t, app, "other", 3, false)
	addChannel(t, app, "private", 3, true)
	addChannel(t, app, "transient", 0, false)

	client := subscriptions.NewDefaultClient()
	client.Subscribe(TopicPrefix + "room")
	app.SubscriptionsBroker().Register(client)
	t.Cleanup(func() { app.SubscriptionsBroker().Unregister(client.Id()) })

	publish := func(channel, body string) string {
		var result struct {
			OK bool   `json:"ok"`
			ID string `json:"id"`
		}
		request(t, h, "POST", channel, body, http.StatusOK, &result)
		if !result.OK || !cursorRe.MatchString(result.ID) {
			t.Fatalf("invalid publish response: %+v", result)
		}
		return result.ID
	}
	first := publish("room", `{"event":"first","payload":"true"}`)
	select {
	case m := <-client.Channel():
		var msg Message
		if err := json.Unmarshal(m.Data, &msg); err != nil || msg.ID != first || msg.Payload != "true" {
			t.Fatalf("invalid live message: %s (%v)", m.Data, err)
		}
	case <-time.After(time.Second):
		t.Fatal("no live message")
	}
	app.SubscriptionsBroker().Unregister(client.Id())
	second := publish("room", `{"event":"second","payload":{"item":2}}`)
	third := publish("room", `{"event":"third"}`)
	wrongRoom := publish("other", `{}`)
	transient := publish("transient", `{}`)

	var page historyPage
	read := func(query string) {
		page = historyPage{}
		request(t, h, "GET", "room/history"+query, "", http.StatusOK, &page)
	}
	read("?limit=2")
	if len(page.Messages) != 2 || page.Messages[0].ID != second || page.NextCursor != third || page.HasMore {
		t.Fatalf("latest window: %+v", page)
	}
	read("?after=" + first + "&limit=1")
	if len(page.Messages) != 1 || page.Messages[0].ID != second || page.NextCursor != second || !page.HasMore {
		t.Fatalf("first recovery page: %+v", page)
	}
	read("?after=" + second)
	if len(page.Messages) != 1 || page.Messages[0].ID != third || page.NextCursor != third || page.HasMore {
		t.Fatalf("second recovery page: %+v", page)
	}
	read("?after=" + third)
	if page.Messages == nil || len(page.Messages) != 0 || page.NextCursor != third || page.HasMore {
		t.Fatalf("tail recovery page: %+v", page)
	}
	request(t, h, "GET", "room/history?after=bad", "", http.StatusBadRequest, nil)
	request(t, h, "GET", "room/history?after="+wrongRoom, "", http.StatusConflict, nil)
	request(t, h, "GET", "private/history?after="+third, "", http.StatusForbidden, nil)
	request(t, h, "POST", "private", `{}`, http.StatusForbidden, nil)
	request(t, h, "GET", "transient/history?after="+transient, "", http.StatusConflict, nil)

	publish("room", `{"event":"fourth"}`)
	var gap struct {
		Data map[string]string `json:"data"`
	}
	request(t, h, "GET", "room/history?after="+first, "", http.StatusConflict, &gap)
	if gap.Data["code"] != "history_gap" {
		t.Fatalf("invalid gap code: %+v", gap)
	}
}

func TestBroadcastRollbackDoesNotDispatch(t *testing.T) {
	app, _ := setup(t)
	addChannel(t, app, "room", 3, false)
	watcher := subscriptions.NewDefaultClient()
	watcher.Subscribe(TopicPrefix + "room")
	app.SubscriptionsBroker().Register(watcher)
	defer app.SubscriptionsBroker().Unregister(watcher.Id())
	rollback := errors.New("rollback")
	err := app.RunInTransaction(func(tx core.App) error {
		if err := Publish(tx, "room", "rolled_back", nil, ""); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	select {
	case <-watcher.Channel():
		t.Fatal("rolled-back message was dispatched")
	case <-time.After(50 * time.Millisecond):
	}
	page, err := readHistory(app, "room", "", 50)
	if err != nil || len(page.Messages) != 0 {
		t.Fatalf("rolled-back message was stored: %+v %v", page, err)
	}
}

func TestBroadcastChannelChangesInvalidateOldHistory(t *testing.T) {
	app, h := setup(t)
	addChannel(t, app, "room", 3, false)
	publish := func() string {
		var result map[string]any
		request(t, h, "POST", "room", `{}`, http.StatusOK, &result)
		return result["id"].(string)
	}
	old := publish()
	r := channel(app, "room")
	for _, keep := range []int{0, 3} {
		r.Set("history", keep)
		if err := app.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	request(t, h, "GET", "room/history?after="+old, "", http.StatusConflict, nil)
	old = publish()
	r.Set("name", "renamed")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	request(t, h, "GET", "renamed/history?after="+old, "", http.StatusConflict, nil)
	addChannel(t, app, "room", 3, false)
	request(t, h, "GET", "room/history?after="+old, "", http.StatusConflict, nil)
	old = publish()
	if err := app.Delete(channel(app, "room")); err != nil {
		t.Fatal(err)
	}
	addChannel(t, app, "room", 3, false)
	request(t, h, "GET", "room/history?after="+old, "", http.StatusConflict, nil)
}
