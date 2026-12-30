package livetotals_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/livetotals"
	"github.com/segz7448/novabase/tests"
)

type event struct{ name, data string }

type client struct {
	id     string
	events chan event
}

type fixture struct {
	app    *tests.TestApp
	server *httptest.Server
	col    *core.Collection
}

func setup(t *testing.T, rule *string, catchUp time.Duration) *fixture {
	app, _ := tests.NewTestApp()
	t.Cleanup(app.Cleanup)

	col := core.NewBaseCollection("sales")
	col.ListRule = rule
	col.Fields.Add(&core.NumberField{Name: "amount"}, &core.TextField{Name: "owner"}, &core.NumberField{Name: "secret", Hidden: true})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	if err := livetotals.Register(app, "sales.amount,sales.secret", livetotals.Timing{MinGap: 5 * time.Millisecond, CatchUp: catchUp}); err != nil {
		t.Fatal(err)
	}
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(mux)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	return &fixture{app, server, col}
}

func (f *fixture) connect(t *testing.T) *client {
	res, err := http.Get(f.server.URL + "/api/realtime")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	c := &client{events: make(chan event, 256)}
	ready := make(chan struct{})
	go func() {
		r := bufio.NewReader(res.Body)
		var e event
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\n")
			switch {
			case strings.HasPrefix(line, "id:"):
				if c.id == "" {
					c.id = strings.TrimSpace(line[3:])
				}
			case strings.HasPrefix(line, "event:"):
				e.name = strings.TrimSpace(line[6:])
			case strings.HasPrefix(line, "data:"):
				e.data = strings.TrimSpace(line[5:])
			case line == "":
				if e.name == "PB_CONNECT" || strings.HasSuffix(e.name, "_CONNECT") {
					close(ready)
				} else if e.name != "" {
					c.events <- e
				}
				e = event{}
			}
		}
	}()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("no connect event")
	}
	return c
}

func (f *fixture) subscribe(t *testing.T, c *client, token string, want int, topics ...string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"clientId": c.id, "subscriptions": topics})
	req, _ := http.NewRequest("POST", f.server.URL+"/api/realtime", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != want {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("subscribe %v: %d %s", topics, res.StatusCode, b)
	}
}

type total struct {
	Count  int `json:"count"`
	Fields map[string]struct {
		Sum float64 `json:"sum"`
	} `json:"fields"`
	Error *struct {
		Status int `json:"status"`
	} `json:"error"`
}

// until reads pushes until the latest one matches "count/sum".
func (c *client) until(t *testing.T, topic, want string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	last := "nothing"
	for {
		select {
		case e := <-c.events:
			if e.name != topic {
				continue
			}
			var v total
			if err := json.Unmarshal([]byte(e.data), &v); err != nil {
				t.Fatal(err)
			}
			if v.Error != nil {
				last = fmt.Sprint("error ", v.Error.Status)
			} else {
				last = fmt.Sprintf("%d/%v", v.Count, v.Fields["amount"].Sum)
			}
			if last == want {
				return
			}
		case <-deadline:
			t.Fatalf("%s: want %s, last %s", topic, want, last)
		}
	}
}

func (c *client) quiet(t *testing.T) {
	t.Helper()
	select {
	case e := <-c.events:
		t.Fatalf("unexpected push %v", e)
	case <-time.After(200 * time.Millisecond):
	}
}

func (f *fixture) add(t *testing.T, app core.App, owner string, amount float64) *core.Record {
	t.Helper()
	r := core.NewRecord(f.col)
	r.Set("owner", owner)
	r.Set("amount", amount)
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *fixture) user(t *testing.T, email string) (*core.Record, string) {
	users, err := f.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(users)
	r.SetEmail(email)
	r.SetPassword("1234567890")
	if err := f.app.Save(r); err != nil {
		t.Fatal(err)
	}
	token, err := r.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	return r, token
}

const topic = "novabase-totals/sales?metrics=amount"

func TestPushesOnCommittedChanges(t *testing.T) {
	rule := ""
	f := setup(t, &rule, time.Hour)
	_, token := f.user(t, "a@example.test")
	c := f.connect(t)
	f.add(t, f.app, "a", 5)
	f.subscribe(t, c, token, 204, topic)
	c.until(t, topic, "1/5")

	r := f.add(t, f.app, "a", 7)
	c.until(t, topic, "2/12")
	r.Set("amount", 10)
	if err := f.app.Save(r); err != nil {
		t.Fatal(err)
	}
	c.until(t, topic, "2/15")
	if err := f.app.Delete(r); err != nil {
		t.Fatal(err)
	}
	c.until(t, topic, "1/5")

	// unchanged totals are not pushed again
	first, _ := f.app.FindFirstRecordByData("sales", "owner", "a")
	first.Set("owner", "b")
	if err := f.app.Save(first); err != nil {
		t.Fatal(err)
	}
	c.quiet(t)

	// nothing for rolled back writes, one final value for a committed burst
	_ = f.app.RunInTransaction(func(tx core.App) error {
		f.add(t, tx, "a", 1000)
		return fmt.Errorf("rollback")
	})
	c.quiet(t)
	if err := f.app.RunInTransaction(func(tx core.App) error {
		for range 200 {
			f.add(t, tx, "a", 1)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c.until(t, topic, "201/205")
	c.quiet(t)

	// subscribing again answers again
	f.subscribe(t, c, token, 204, topic)
	c.until(t, topic, "201/205")
}

func TestAccessRules(t *testing.T) {
	rule := "owner = @request.auth.id"
	f := setup(t, &rule, time.Hour)
	alice, aliceToken := f.user(t, "alice@example.test")
	bob, bobToken := f.user(t, "bob@example.test")
	a, b := f.connect(t), f.connect(t)

	f.subscribe(t, a, "", 403, topic)
	f.subscribe(t, a, aliceToken, 400, "novabase-totals/sales?metrics=secret")
	f.subscribe(t, a, aliceToken, 400, "novabase-totals/sales?metrics=owner")
	f.subscribe(t, a, aliceToken, 400, "novabase-totals/sales?filter=secret%3E0")
	f.subscribe(t, a, aliceToken, 404, "novabase-totals/users")
	f.subscribe(t, a, aliceToken, 404, "novabase-totals/nope")

	f.subscribe(t, a, aliceToken, 204, topic)
	f.subscribe(t, b, bobToken, 204, topic)
	a.until(t, topic, "0/0")
	b.until(t, topic, "0/0")

	f.add(t, f.app, alice.Id, 3)
	a.until(t, topic, "1/3")
	b.quiet(t)
	f.add(t, f.app, bob.Id, 4)
	b.until(t, topic, "1/4")
	a.quiet(t)

	// locking the list rule stops the totals instead of leaving stale ones
	f.col.ListRule = nil
	if err := f.app.Save(f.col); err != nil {
		t.Fatal(err)
	}
	a.until(t, topic, "error 403")
}

func TestFilterAndRawWriteCatchUp(t *testing.T) {
	rule := ""
	f := setup(t, &rule, 100*time.Millisecond)
	_, token := f.user(t, "a@example.test")
	c := f.connect(t)
	filtered := topic + "&filter=" + "owner%3D%27a%27"
	f.subscribe(t, c, token, 204, filtered)
	c.until(t, filtered, "0/0")
	f.add(t, f.app, "other", 9)
	f.add(t, f.app, "a", 2)
	c.until(t, filtered, "1/2")
	if _, err := f.app.DB().NewQuery("UPDATE sales SET amount = 20 WHERE owner = 'a'").Execute(); err != nil {
		t.Fatal(err)
	}
	c.until(t, filtered, "1/20")
}
