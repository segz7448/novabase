// Package broadcast adds pub/sub channels on top of the realtime connection.
//
// A channel is a record in _nb_channels:
//
//	name            channel name
//	subscribe_rule, publish_rule   rule expressions, empty means everyone
//	subscribe_superuser_only, publish_superuser_only   lock the action to superusers
//	history         number of recent messages kept for replay (0 = none)
//
// Superusers always pass. Rules use the normal NovaBase rule syntax and are
// evaluated with the channel as the record and the caller as @request.auth,
// for example:
//
//	@request.auth.id != ""
//	@request.auth.role = "staff"
//	@request.body.event != "admin" && @request.auth.verified = true
//
// Clients subscribe to the realtime topic "broadcast/<channel>". Messages are
// published with
//
//	POST /api/novabase/broadcast/{channel}   {"event": "...", "payload": {...}}
//
// and replayed with GET /api/novabase/broadcast/{channel}/history?limit=50.
// Go code can call Publish directly.
package broadcast

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/subscriptions"
)

const (
	ChannelsCollection = "_nb_channels"
	LogCollection      = "_nb_broadcast_log"
	TopicPrefix        = "broadcast/"
)

var nameRe = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,64}$`)

// Message is the realtime message body.
type Message struct {
	Channel string `json:"channel"`
	Event   string `json:"event"`
	Payload any    `json:"payload"`
	Sender  string `json:"sender,omitempty"`
	Time    string `json:"time"`
}

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App) {
	if err := Register(app); err != nil {
		panic(err)
	}
}

// Register registers the broadcast plugin.
func Register(app core.App) error {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return ensure(e.App)
	})

	// authorize subscriptions to broadcast channels
	app.OnRealtimeSubscribeRequest().Bind(&hook.Handler[*core.RealtimeSubscribeRequestEvent]{
		Priority: -9999,
		Func: func(e *core.RealtimeSubscribeRequestEvent) error {
			for _, sub := range e.Subscriptions {
				if !strings.HasPrefix(sub, TopicPrefix) {
					continue
				}
				name, _, _ := strings.Cut(strings.TrimPrefix(sub, TopicPrefix), "?")
				ch := channel(e.App, name)
				if ch == nil {
					return e.NotFoundError("Unknown broadcast channel.", nil)
				}
				ok, err := allowed(e.App, ch, "subscribe_rule", e.Auth, nil)
				if err != nil || !ok {
					return e.ForbiddenError("You are not allowed to subscribe to this channel.", nil)
				}
			}
			return e.Next()
		},
	})

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST("/api/novabase/broadcast/{channel}", publishHTTP)
		e.Router.GET("/api/novabase/broadcast/{channel}/history", historyHTTP)
		return e.Next()
	})
	return nil
}

func ensure(app core.App) error {
	if _, err := app.FindCollectionByNameOrId(ChannelsCollection); err != nil {
		c := core.NewBaseCollection(ChannelsCollection)
		c.System = true
		c.Fields.Add(
			&core.TextField{Name: "name", Required: true, Pattern: nameRe.String()},
			&core.TextField{Name: "subscribe_rule"},
			&core.TextField{Name: "publish_rule"},
			&core.BoolField{Name: "subscribe_superuser_only"},
			&core.BoolField{Name: "publish_superuser_only"},
			&core.NumberField{Name: "history"},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		c.AddIndex("idx_nb_channels_name", true, "name", "")
		if err := app.Save(c); err != nil {
			return err
		}
	}
	if _, err := app.FindCollectionByNameOrId(LogCollection); err != nil {
		c := core.NewBaseCollection(LogCollection)
		c.System = true
		c.Fields.Add(
			&core.TextField{Name: "channel", Required: true},
			&core.TextField{Name: "event"},
			&core.JSONField{Name: "payload", MaxSize: 1 << 20},
			&core.TextField{Name: "sender"},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		c.AddIndex("idx_nb_bclog_channel", false, "channel, created", "")
		return app.Save(c)
	}
	return nil
}

func channel(app core.App, name string) *core.Record {
	if !nameRe.MatchString(name) {
		return nil
	}
	r, err := app.FindFirstRecordByData(ChannelsCollection, "name", name)
	if err != nil {
		return nil
	}
	return r
}

// allowed evaluates the channel's subscribe or publish rule.
//
// The rule is stored in a text field, so an empty value cannot tell "everyone"
// from "unset". The *_superuser_only flags make the safe default explicit:
// when the flag is true only superusers pass. When it is false and the rule is
// empty, everyone passes.
func allowed(app core.App, ch *core.Record, which string, auth *core.Record, body map[string]any) (bool, error) {
	if auth != nil && auth.IsSuperuser() {
		return true, nil
	}
	if ch.GetBool(strings.TrimSuffix(which, "_rule") + "_superuser_only") {
		return false, nil
	}
	rule := ch.GetString(which)
	if strings.TrimSpace(rule) == "" {
		return true, nil
	}
	info := &core.RequestInfo{Auth: auth, Body: body, Method: "POST", Context: core.RequestInfoContextRealtime,
		Query: map[string]string{}, Headers: map[string]string{}}
	return app.CanAccessRecord(ch, info, &rule)
}

// Publish sends a message to a channel from Go code, skipping the rules.
func Publish(app core.App, name, event string, payload any, sender string) error {
	ch := channel(app, name)
	if ch == nil {
		return errors.New("unknown channel")
	}
	return publish(app, ch, event, payload, sender)
}

func publish(app core.App, ch *core.Record, event string, payload any, sender string) error {
	name := ch.GetString("name")
	msg := Message{Channel: name, Event: event, Payload: payload, Sender: sender, Time: time.Now().UTC().Format(time.RFC3339Nano)}
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if keep := ch.GetInt("history"); keep > 0 {
		if col, err := app.FindCollectionByNameOrId(LogCollection); err == nil {
			r := core.NewRecord(col)
			r.Set("channel", name)
			r.Set("event", event)
			r.Set("payload", payload)
			r.Set("sender", sender)
			if app.Save(r) == nil {
				app.DB().NewQuery("DELETE FROM " + LogCollection + " WHERE channel={:c} AND id NOT IN (SELECT id FROM " + LogCollection + " WHERE channel={:c} ORDER BY created DESC, rowid DESC LIMIT {:n})").
					Bind(dbx.Params{"c": name, "n": keep}).Execute()
			}
		}
	}
	topic := TopicPrefix + name
	sm := subscriptions.Message{Name: topic, Data: data}
	for _, c := range app.SubscriptionsBroker().Clients() {
		if c.IsDiscarded() {
			continue
		}
		for k := range c.Subscriptions(topic) {
			if k == topic || strings.HasPrefix(k, topic+"?") {
				go c.Send(sm) // Send blocks until the client reads
				break
			}
		}
	}
	return nil
}

func publishHTTP(e *core.RequestEvent) error {
	ch := channel(e.App, e.Request.PathValue("channel"))
	if ch == nil {
		return e.NotFoundError("Unknown broadcast channel.", nil)
	}
	var in struct {
		Event   string `json:"event"`
		Payload any    `json:"payload"`
	}
	if err := e.BindBody(&in); err != nil {
		return e.BadRequestError("Invalid body.", err)
	}
	if in.Event == "" {
		in.Event = "message"
	}
	ok, err := allowed(e.App, ch, "publish_rule", e.Auth, map[string]any{"event": in.Event, "payload": in.Payload})
	if err != nil || !ok {
		return e.ForbiddenError("You are not allowed to publish to this channel.", nil)
	}
	sender := ""
	if e.Auth != nil {
		sender = e.Auth.Collection().Name + ":" + e.Auth.Id
	}
	if err := publish(e.App, ch, in.Event, in.Payload, sender); err != nil {
		return e.InternalServerError("", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"ok": true})
}

func historyHTTP(e *core.RequestEvent) error {
	ch := channel(e.App, e.Request.PathValue("channel"))
	if ch == nil {
		return e.NotFoundError("Unknown broadcast channel.", nil)
	}
	ok, err := allowed(e.App, ch, "subscribe_rule", e.Auth, nil)
	if err != nil || !ok {
		return e.ForbiddenError("You are not allowed to read this channel.", nil)
	}
	limit := 50
	if n, err := strconv.Atoi(e.Request.URL.Query().Get("limit")); err == nil && n > 0 && n <= 500 {
		limit = n
	}
	recs, err := e.App.FindRecordsByFilter(LogCollection, "channel = {:c}", "-created", limit, 0, dbx.Params{"c": ch.GetString("name")})
	if err != nil {
		return e.InternalServerError("", err)
	}
	out := make([]Message, 0, len(recs))
	for i := len(recs) - 1; i >= 0; i-- {
		r := recs[i]
		var payload any
		_ = json.Unmarshal([]byte(r.GetString("payload")), &payload)
		out = append(out, Message{Channel: ch.GetString("name"), Event: r.GetString("event"), Payload: payload, Sender: r.GetString("sender"), Time: r.GetString("created")})
	}
	return e.JSON(http.StatusOK, map[string]any{"messages": out})
}
