// Package presence shows who is online.
//
// It is derived from the live realtime (SSE) connections, so there is nothing
// to keep in sync and nothing stored on disk:
//
//   - GET /api/novabase/presence (any signed in user) lists the online users.
//   - Subscribe to the "novabase/presence" realtime topic to receive "join"
//     and "leave" events as users come and go.
//
// A user counts as online while at least one authenticated realtime
// connection is open. Several tabs or devices of one user count as one user.
package presence

import (
	"encoding/json"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/subscriptions"
)

// Topic is the realtime subscription that receives join/leave events.
const Topic = "novabase/presence"

// User is one online user.
type User struct {
	Collection  string    `json:"collection"`
	ID          string    `json:"id"`
	Name        string    `json:"name,omitempty"`
	Connections int       `json:"connections"`
	Since       time.Time `json:"since"`
}

// Event is the realtime message body.
type Event struct {
	Type   string `json:"type"` // join | leave
	User   User   `json:"user"`
	Online int    `json:"online"`
}

type plugin struct {
	app   core.App
	mu    sync.Mutex
	known map[key]*User
}

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App) {
	if err := Register(app); err != nil {
		panic(err)
	}
}

// Register registers the presence plugin.
func Register(app core.App) error {
	p := &plugin{app: app, known: map[key]*User{}}

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET("/api/novabase/presence", p.list).Bind(apis.RequireAuth())
		return e.Next()
	})

	// a client upgrades from guest to authenticated on its subscribe request
	app.OnRealtimeSubscribeRequest().Bind(&hook.Handler[*core.RealtimeSubscribeRequestEvent]{
		Priority: 9999,
		Func: func(e *core.RealtimeSubscribeRequestEvent) error {
			if err := e.Next(); err != nil {
				return err
			}
			p.sync()
			return nil
		},
	})

	// the connection handler blocks for the lifetime of the connection
	app.OnRealtimeConnectRequest().Bind(&hook.Handler[*core.RealtimeConnectRequestEvent]{
		Priority: 9999,
		Func: func(e *core.RealtimeConnectRequestEvent) error {
			err := e.Next()
			// the broker has already unregistered the client at this point
			p.sync()
			return err
		},
	})
	return nil
}

type key struct{ col, id string }

// online returns the current online users keyed by collection+id.
func online(app core.App) map[key]*User {
	out := map[key]*User{}
	for _, c := range app.SubscriptionsBroker().Clients() {
		rec, _ := c.Get(apis.RealtimeClientAuthKey).(*core.Record)
		if rec == nil || c.IsDiscarded() {
			continue
		}
		k := key{rec.Collection().Name, rec.Id}
		u := out[k]
		if u == nil {
			u = &User{Collection: k.col, ID: k.id, Name: displayName(rec), Since: time.Now().UTC()}
			out[k] = u
		}
		u.Connections++
	}
	return out
}

func displayName(r *core.Record) string {
	for _, f := range []string{"name", "username", "email"} {
		if r.Collection().Fields.GetByName(f) != nil {
			if v := r.GetString(f); v != "" {
				return v
			}
		}
	}
	return ""
}

// sync compares the live connections with the last known state and
// broadcasts a join or leave event for every user that changed.
func (p *plugin) sync() {
	p.mu.Lock()
	after := online(p.app)
	var events []Event
	for k, u := range after {
		if old, was := p.known[k]; was {
			u.Since = old.Since
		} else {
			events = append(events, Event{Type: "join", User: *u, Online: len(after)})
		}
	}
	for k, u := range p.known {
		if _, still := after[k]; !still {
			events = append(events, Event{Type: "leave", User: *u, Online: len(after)})
		}
	}
	p.known = after
	p.mu.Unlock()

	for _, ev := range events {
		p.broadcast(ev)
	}
}

func (p *plugin) broadcast(ev Event) {
	data, _ := json.Marshal(ev)
	msg := subscriptions.Message{Name: Topic, Data: data}
	for _, c := range p.app.SubscriptionsBroker().Clients() {
		if c.IsDiscarded() || !c.HasSubscription(Topic) {
			continue
		}
		go c.Send(msg) // Send blocks until the client reads; never stall the caller
	}
}

func (p *plugin) list(e *core.RequestEvent) error {
	users := make([]User, 0)
	p.mu.Lock()
	for k, u := range online(e.App) {
		if old, ok := p.known[k]; ok {
			u.Since = old.Since
		}
		users = append(users, *u)
	}
	p.mu.Unlock()
	sort.Slice(users, func(i, j int) bool { return users[i].ID < users[j].ID })
	return e.JSON(http.StatusOK, map[string]any{"online": len(users), "users": users})
}
