// Package presence reports online users over realtime SSE. The legacy global
// roster is superuser-only. Named rooms require authenticated clients and are
// governed by an administrator-defined membership rule.
package presence

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/subscriptions"
)

const (
	Topic           = "novabase/presence"
	RoomsCollection = "_nb_presence_rooms"
)

var roomNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,64}$`)

// User is one online user. Private account fields are never included.
type User struct {
	Collection  string    `json:"collection"`
	ID          string    `json:"id"`
	Name        string    `json:"name,omitempty"`
	Connections int       `json:"connections"`
	Since       time.Time `json:"since"`
}

// Event is the realtime message body. RoomID identifies the current room
// configuration, preventing messages for a deleted room from reaching a room
// recreated with the same name.
type Event struct {
	Type   string `json:"type"` // join | leave
	User   User   `json:"user"`
	Online int    `json:"online"`
	RoomID string `json:"roomId,omitempty"`
}

type plugin struct {
	app             core.App
	mu              sync.Mutex
	known           map[string]map[key]*User // keyed by room record ID; empty means global
	previousRooms   map[string]*core.Record
	quietCheckpoint func()
	quietCleanup    func()
}

func MustRegister(app core.App) {
	if err := Register(app); err != nil {
		panic(err)
	}
}

func Register(app core.App) error {
	p := &plugin{app: app, known: map[string]map[key]*User{}}

	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if err := ensureLifecycle(e.App); err != nil {
			return err
		}
		if _, err := e.App.FindCollectionByNameOrId(RoomsCollection); err == nil {
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		c := core.NewBaseCollection(RoomsCollection)
		c.System = true
		c.Fields.Add(&core.TextField{Name: "name", Required: true, Pattern: roomNamePattern.String()},
			&core.TextField{Name: "access_rule", Max: 3000})
		c.AddIndex("idx_nb_presence_room_name", true, "name", "")
		return e.App.Save(c)
	})

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET("/api/novabase/presence", p.list).Bind(apis.RequireSuperuserAuth())
		e.Router.GET("/api/novabase/presence/{room}", p.list).Bind(apis.RequireAuth())
		p.bindLifecycle(e)
		return e.Next()
	})

	app.OnRealtimeSubscribeRequest().Bind(&hook.Handler[*core.RealtimeSubscribeRequestEvent]{
		Priority: -9999,
		Func: func(e *core.RealtimeSubscribeRequestEvent) error {
			for _, sub := range e.Subscriptions {
				topic, _, _ := strings.Cut(sub, "?")
				name, ok := presenceTopic(topic)
				if !ok {
					continue
				}
				if e.Auth == nil || (topic == Topic && !e.Auth.IsSuperuser()) {
					return e.ForbiddenError("You are not allowed to subscribe to this presence topic.", nil)
				}
				if topic == Topic {
					continue
				}
				if room := findRoom(e.App, name); room == nil || !roomAllowed(e.App, room, e.Auth) {
					return e.ForbiddenError("You are not allowed to subscribe to this presence topic.", nil)
				}
			}
			if err := e.Next(); err != nil {
				return err
			}
			p.sync()
			return nil
		},
	})

	// Recheck when a queued message actually reaches SSE. Policy or account
	// changes do not require the client to resubscribe to take effect.
	app.OnRealtimeMessageSend().Bind(&hook.Handler[*core.RealtimeMessageEvent]{
		Priority: -9999,
		Func: func(e *core.RealtimeMessageEvent) error {
			topic := e.Message.Name
			name, ok := presenceTopic(topic)
			if !ok {
				return e.Next()
			}
			auth := clientAuth(e.Client)
			if auth == nil || !subscribed(e.Client, topic) {
				return nil
			}
			if topic == Topic {
				if !auth.IsSuperuser() {
					return nil
				}
				return e.Next()
			}
			room := findRoom(e.App, name)
			var ev Event
			if room == nil || json.Unmarshal(e.Message.Data, &ev) != nil || ev.RoomID != room.Id || !roomAllowed(e.App, room, auth) {
				return nil
			}
			return e.Next()
		},
	})

	app.OnRealtimeConnectRequest().Bind(&hook.Handler[*core.RealtimeConnectRequestEvent]{
		Priority: 9999,
		Func: func(e *core.RealtimeConnectRequestEvent) error {
			err := e.Next() // broker unregisters on disconnect before returning
			p.sync()
			return err
		},
	})

	// Realtime refreshes the connection's auth before our hooks run. This
	// reconciles room rosters on permission and auth revocation without polling.
	refresh := func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if e.Record.Collection().IsAuth() || e.Record.Collection().Name == RoomsCollection {
			p.sync()
		}
		return nil
	}
	app.OnRecordAfterUpdateSuccess().BindFunc(refresh)
	app.OnRecordAfterDeleteSuccess().BindFunc(refresh)
	p.quietCheckpoint = core.QuietCron(app, "__nbPresenceCheckpoint__", "* * * * *", func() (bool, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.previousRooms) > 0, nil
	}, p.checkpointActive)
	p.quietCleanup = core.QuietDataCron(app, false, "__nbPresenceCleanup__", "11 * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_presence_lease UNION ALL SELECT 1 FROM _nb_presence_seen UNION ALL SELECT 1 FROM _nb_presence_checkpoint)`, func() {
		now := time.Now()
		_, err := app.DB().NewQuery(`DELETE FROM _nb_presence_lease WHERE expires < {:now}; DELETE FROM _nb_presence_seen WHERE seen < {:retention}; DELETE FROM _nb_presence_checkpoint WHERE seen < {:retention};`).Bind(dbx.Params{"now": now.UnixMilli(), "retention": now.Add(-30 * 24 * time.Hour).UnixMilli()}).Execute()
		if err != nil {
			app.Logger().Warn("Could not prune presence history", "error", err)
		}
	})
	return nil
}

func presenceTopic(topic string) (string, bool) {
	if topic == Topic {
		return "", true
	}
	return strings.CutPrefix(topic, Topic+"/")
}

func subscribed(c subscriptions.Client, topic string) bool {
	return len(c.Subscriptions(topic+"?")) > 0
}

func clientAuth(c subscriptions.Client) *core.Record {
	r, _ := c.Get(apis.RealtimeClientAuthKey).(*core.Record)
	return r
}

func findRoom(app core.App, name string) *core.Record {
	if !roomNamePattern.MatchString(name) {
		return nil
	}
	r, err := app.FindFirstRecordByData(RoomsCollection, "name", name)
	if err != nil {
		return nil
	}
	return r
}

func roomAllowed(app core.App, room, auth *core.Record) bool {
	if auth == nil || room == nil {
		return false
	}
	if auth.IsSuperuser() {
		return true
	}
	rule := strings.TrimSpace(room.GetString("access_rule"))
	if rule == "" {
		return false
	}
	allowed, err := app.CanAccessRecord(room, &core.RequestInfo{
		Auth: auth, Method: "GET", Context: core.RequestInfoContextRealtime,
		Body: map[string]any{}, Headers: map[string]string{}, Query: map[string]string{},
	}, &rule)
	return err == nil && allowed
}

type key struct{ col, id string }

func (p *plugin) snapshot(room *core.Record, clients map[string]subscriptions.Client, before map[key]*User) map[key]*User {
	out := map[key]*User{}
	for _, c := range clients {
		rec := clientAuth(c)
		if rec == nil || c.IsDiscarded() {
			continue
		}
		if room != nil && (!subscribed(c, Topic+"/"+room.GetString("name")) || !roomAllowed(p.app, room, rec)) {
			continue
		}
		k := key{rec.Collection().Id, rec.Id}
		u := out[k]
		if u == nil {
			u = &User{Collection: rec.Collection().Name, ID: k.id, Name: displayName(rec), Since: time.Now().UTC()}
			if old := before[k]; old != nil {
				u.Since = old.Since
			}
			out[k] = u
		}
		u.Connections++
	}
	return out
}

func displayName(r *core.Record) string {
	for _, f := range []string{"name", "username"} {
		if field := r.Collection().Fields.GetByName(f); field != nil && !field.GetHidden() {
			if v := r.GetString(f); v != "" {
				return v
			}
		}
	}
	return ""
}

func (p *plugin) sync() {
	p.mu.Lock()
	defer p.mu.Unlock()
	clients := p.app.SubscriptionsBroker().Clients()
	// Resolve only rooms with an active subscription; an idle configured room
	// does not take work on every unrelated realtime connection change.
	rooms := map[string]*core.Record{"": nil}
	for _, c := range clients {
		for topic := range c.Subscriptions(Topic + "/") {
			base, _, _ := strings.Cut(topic, "?")
			name, _ := presenceTopic(base)
			if _, seen := rooms[name]; !seen {
				rooms[name] = findRoom(p.app, name)
			}
		}
	}
	// Revisit an empty room once so the final departure gets persisted.
	for _, room := range p.previousRooms {
		name := room.GetString("name")
		if _, exists := rooms[name]; !exists {
			rooms[name] = findRoom(p.app, name)
		}
	}
	current := map[string]map[key]*User{}
	remember := map[string]*core.Record{}
	for name, room := range rooms {
		roomID, topic := "", Topic
		if name != "" {
			if room == nil {
				continue
			}
			roomID, topic = room.Id, Topic+"/"+name
		}
		before := p.known[roomID]
		after := p.snapshot(room, clients, before)
		current[roomID] = after
		if room != nil && len(after) > 0 {
			remember[roomID] = room
		}
		for k, u := range after {
			if before[k] == nil {
				if room != nil {
					p.checkpoint(room, k, time.Now())
				}
				p.broadcast(clients, room, topic, Event{Type: "join", User: *u, Online: len(after), RoomID: roomID})
			}
		}
		for k, u := range before {
			if after[k] == nil {
				if room != nil {
					p.noteLastSeen(room, k)
				}
				p.broadcast(clients, room, topic, Event{Type: "leave", User: *u, Online: len(after), RoomID: roomID})
			}
		}
	}
	p.known = current
	p.previousRooms = remember
	if p.quietCheckpoint != nil {
		p.quietCheckpoint()
	}
}

func (p *plugin) broadcast(clients map[string]subscriptions.Client, room *core.Record, topic string, ev Event) {
	data, _ := json.Marshal(ev)
	msg := subscriptions.Message{Name: topic, Data: data}
	for _, c := range clients {
		auth := clientAuth(c)
		if c.IsDiscarded() || !subscribed(c, topic) || auth == nil {
			continue
		}
		if (room == nil && auth.IsSuperuser()) || (room != nil && roomAllowed(p.app, room, auth)) {
			go c.Send(msg)
		}
	}
}

func (p *plugin) list(e *core.RequestEvent) error {
	var room *core.Record
	roomID := ""
	if name := e.Request.PathValue("room"); name != "" {
		room = findRoom(e.App, name)
		if !roomAllowed(e.App, room, e.Auth) {
			return e.ForbiddenError("You are not allowed to view this presence room.", nil)
		}
		roomID = room.Id
	}
	users := make([]User, 0)
	p.mu.Lock()
	for _, u := range p.snapshot(room, e.App.SubscriptionsBroker().Clients(), p.known[roomID]) {
		users = append(users, *u)
	}
	p.mu.Unlock()
	sort.Slice(users, func(i, j int) bool {
		if users[i].Collection == users[j].Collection {
			return users[i].ID < users[j].ID
		}
		return users[i].Collection < users[j].Collection
	})
	return e.JSON(http.StatusOK, map[string]any{"online": len(users), "users": users})
}
