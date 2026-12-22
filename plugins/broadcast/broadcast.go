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
// See docs/broadcast-recovery.md for cursor-based reconnect recovery.
// Go code can call Publish directly.
package broadcast

import (
	"database/sql"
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
	"github.com/segz7448/novabase/tools/security"
	"github.com/segz7448/novabase/tools/subscriptions"
	"github.com/segz7448/novabase/tools/types"
)

const (
	ChannelsCollection = "_nb_channels"
	LogCollection      = "_nb_broadcast_log"
	TopicPrefix        = "broadcast/"
)

var (
	nameRe        = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,64}$`)
	cursorRe      = regexp.MustCompile(`^[a-z0-9]{15}$`)
	errHistoryGap = errors.New("broadcast history cursor is unavailable")
)

// Message is the realtime message body.
type Message struct {
	ID      string `json:"id"`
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
		if err := ensure(e.App); err != nil {
			return err
		}
		if err := ensureRetries(e.App); err != nil {
			return err
		}
		return ensureDatabaseRoutes(e.App)
	})

	app.Store().Set("broadcast.quiet.retention", core.QuietDataCron(app, false, "__nbBroadcastRetryCleanup__", "23 * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_broadcast_retries)`, func() {
		if err := pruneRetries(app, time.Now()); err != nil {
			app.Logger().Error("Clean up broadcast retry keys", "error", err.Error())
		}
	}))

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

	bindDatabaseRoutes(app)

	// A channel name is part of the routing address. Invalidate stale history
	// when its name changes, it is deleted, or replay is turned off.
	app.OnRecordUpdate(ChannelsCollection).BindFunc(func(e *core.RecordEvent) error {
		return withChannelChange(e, func(tx core.App, old *core.Record) error {
			if err := guardDatabaseRoutePolicy(tx, old, e.Record); err != nil {
				return err
			}
			oldName, newName := old.GetString("name"), e.Record.GetString("name")
			if oldName != newName {
				return clearHistory(tx, oldName, newName)
			}
			return trimHistory(tx, newName, e.Record.GetInt("history"))
		})
	})
	app.OnRecordDelete(ChannelsCollection).BindFunc(func(e *core.RecordEvent) error {
		return withChannelChange(e, func(tx core.App, old *core.Record) error {
			if err := clearHistory(tx, old.GetString("name"), old.GetString("name")); err != nil {
				return err
			}
			return clearRetries(tx, old.Id)
		})
	})

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST("/api/novabase/broadcast/{channel}", publishHTTP)
		e.Router.GET("/api/novabase/broadcast/{channel}/history", historyHTTP)
		return e.Next()
	})
	return nil
}

func ensure(app core.App) error {
	if c, err := app.FindCollectionByNameOrId(ChannelsCollection); err != nil {
		c := core.NewBaseCollection(ChannelsCollection)
		c.System = true
		c.Fields.Add(
			&core.TextField{Name: "name", Required: true, Pattern: nameRe.String()},
			&core.TextField{Name: "subscribe_rule"},
			&core.TextField{Name: "publish_rule"},
			&core.BoolField{Name: "subscribe_superuser_only"},
			&core.BoolField{Name: "subscribe_authenticated_only"},
			&core.BoolField{Name: "publish_superuser_only"},
			&core.NumberField{Name: "history"},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		c.AddIndex("idx_nb_channels_name", true, "name", "")
		if err := app.Save(c); err != nil {
			return err
		}
	} else if c.Fields.GetByName("subscribe_authenticated_only") == nil {
		c.Fields.Add(&core.BoolField{Name: "subscribe_authenticated_only"})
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

func withChannelChange(e *core.RecordEvent, update func(core.App, *core.Record) error) error {
	app := e.App
	return app.RunInTransaction(func(tx core.App) error {
		old, err := tx.FindRecordById(ChannelsCollection, e.Record.Id)
		if err != nil {
			return err
		}
		e.App = tx
		defer func() { e.App = app }()
		if err := e.Next(); err != nil {
			return err
		}
		return update(tx, old)
	})
}

func clearHistory(app core.App, oldName string, newName string) error {
	_, err := app.DB().Delete(LogCollection, dbx.NewExp("channel IN ({:old}, {:new})", dbx.Params{"old": oldName, "new": newName})).Execute()
	return err
}

func trimHistory(app core.App, name string, keep int) error {
	if keep <= 0 {
		return clearHistory(app, name, name)
	}
	_, err := app.DB().NewQuery("DELETE FROM " + LogCollection + " WHERE channel={:c} AND rowid < (SELECT rowid FROM " + LogCollection + " WHERE channel={:c} ORDER BY rowid DESC LIMIT 1 OFFSET {:offset})").
		Bind(dbx.Params{"c": name, "offset": keep - 1}).Execute()
	return err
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
	if (which == "subscribe_rule" && auth == nil && ch.GetBool("subscribe_authenticated_only")) || ch.GetBool(strings.TrimSuffix(which, "_rule")+"_superuser_only") {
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
	_, err := publish(app, ch, event, payload, sender, "", "")
	return err
}

func publish(app core.App, ch *core.Record, event string, payload any, sender, scope, key string) (string, error) {
	name := ch.GetString("name")
	_, databaseChange := payload.(DatabaseChange)
	msg := Message{
		ID:      security.RandomStringWithAlphabet(15, "abcdefghijklmnopqrstuvwxyz0123456789"),
		Channel: name, Event: event, Payload: payload, Sender: sender,
		Time: time.Now().UTC().Format(time.RFC3339Nano),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	duplicate := false
	err = app.RunInTransaction(func(tx core.App) error {
		// Recheck retention inside the transaction. An admin may have disabled
		// replay or renamed the channel after the publish request looked it up.
		current, err := tx.FindRecordById(ChannelsCollection, ch.Id)
		if err != nil {
			return err
		}
		if databaseChange && !hasRestrictedSubscribers(current) {
			return errors.New("database broadcast channel no longer requires authentication")
		}
		if current.GetString("name") != name {
			return errors.New("channel name changed during publish")
		}
		if key != "" {
			id, err := registerRetry(tx, current.Id, scope, key, payloadHash(event, raw), msg.ID, time.Now())
			if err != nil {
				return err
			}
			if id != msg.ID {
				msg.ID, duplicate = id, true
				return nil
			}
		}
		keep := current.GetInt("history")
		if keep <= 0 {
			return nil
		}
		col, err := tx.FindCollectionByNameOrId(LogCollection)
		if err != nil {
			return err
		}
		r := core.NewRecord(col)
		r.Id = msg.ID
		r.Set("channel", name)
		r.Set("event", event)
		r.Set("payload", types.JSONRaw(raw))
		r.Set("sender", sender)
		if err := tx.Save(r); err != nil {
			return err
		}
		msg.Time = r.GetDateTime("created").Time().UTC().Format(time.RFC3339Nano)
		return trimHistory(tx, name, keep)
	})
	if err != nil {
		return "", err
	}
	if duplicate {
		return msg.ID, nil
	}
	msg.Payload = json.RawMessage(raw)
	data, err := json.Marshal(msg)
	if err != nil {
		return "", err
	}
	if tx := app.TxInfo(); tx != nil {
		tx.OnComplete(func(err error) error {
			if err == nil {
				dispatch(app, ch.Id, name, data, databaseChange)
			}
			return nil
		})
	} else {
		dispatch(app, ch.Id, name, data, databaseChange)
	}
	return msg.ID, nil
}

func dispatch(app core.App, channelID, name string, data []byte, databaseChange bool) {
	topic := TopicPrefix + name
	sm := subscriptions.Message{Name: topic, Data: data, Guard: broadcastGuard{channelID, databaseChange}}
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
}

func publishHTTP(e *core.RequestEvent) error {
	ch := channel(e.App, e.Request.PathValue("channel"))
	if ch == nil {
		return e.NotFoundError("Unknown broadcast channel.", nil)
	}
	keys := e.Request.Header.Values("Idempotency-Key")
	key, scope := "", ""
	if len(keys) != 0 {
		if len(keys) != 1 || !retryKeyRe.MatchString(keys[0]) {
			return e.BadRequestError("Invalid Idempotency-Key.", nil)
		}
		if e.Auth == nil {
			return e.UnauthorizedError("Retry-safe publishing requires an authenticated record.", nil)
		}
		key, scope = keys[0], e.Auth.Collection().Id+":"+e.Auth.Id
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
	id, err := publish(e.App, ch, in.Event, in.Payload, sender, scope, key)
	if errors.Is(err, errRetryMismatch) {
		return e.JSON(http.StatusConflict, map[string]any{
			"status": http.StatusConflict, "message": "This Idempotency-Key was already used with a different message.",
			"data": map[string]string{"code": "idempotency_conflict"},
		})
	}
	if errors.Is(err, errRetryCapacity) {
		return e.TooManyRequestsError("Retry-key storage is full. Try again once existing keys expire.", nil)
	}
	if err != nil {
		return e.InternalServerError("", err)
	}
	if wake, ok := e.App.Store().Get("broadcast.quiet.retention").(func()); ok {
		wake()
	}
	return e.JSON(http.StatusOK, map[string]any{"ok": true, "id": id})
}

func historyHTTP(e *core.RequestEvent) error {
	return e.App.RunInTransaction(func(tx core.App) error {
		return channelHistoryHTTP(tx, e)
	})
}

func channelHistoryHTTP(app core.App, e *core.RequestEvent) error {
	ch := channel(app, e.Request.PathValue("channel"))
	if ch == nil {
		return e.NotFoundError("Unknown broadcast channel.", nil)
	}
	ok, err := allowed(app, ch, "subscribe_rule", e.Auth, nil)
	if err != nil || !ok {
		return e.ForbiddenError("You are not allowed to read this channel.", nil)
	}
	limit := 50
	if n, err := strconv.Atoi(e.Request.URL.Query().Get("limit")); err == nil && n > 0 && n <= 500 {
		limit = n
	}
	after := e.Request.URL.Query().Get("after")
	if after != "" && !cursorRe.MatchString(after) {
		return e.BadRequestError("Invalid broadcast history cursor.", nil)
	}
	page := historyPage{Messages: []Message{}}
	if ch.GetInt("history") > 0 {
		page, err = readHistory(app, ch.GetString("name"), after, limit)
	} else if after != "" {
		err = errHistoryGap
	}
	if errors.Is(err, errHistoryGap) {
		return e.JSON(http.StatusConflict, map[string]any{
			"status": http.StatusConflict, "message": "The broadcast history cursor is no longer available.",
			"data": map[string]string{"code": "history_gap"},
		})
	}
	if err != nil {
		return e.InternalServerError("", err)
	}
	return e.JSON(http.StatusOK, page)
}

type historyPage struct {
	Messages   []Message `json:"messages"`
	NextCursor string    `json:"nextCursor"`
	HasMore    bool      `json:"hasMore"`
}

// Use rowid for insertion order, not a millisecond timestamp, which can tie.
// Only record IDs leave the server. Checking the anchor and reading the page
// in one transaction gives a consistent view even when a publish trims history.
func readHistory(app core.App, name, after string, limit int) (historyPage, error) {
	page := historyPage{Messages: []Message{}, NextCursor: after}
	var recs []*core.Record
	query := func(db core.App) error {
		q := db.RecordQuery(LogCollection).Where(dbx.HashExp{"channel": name})
		if after == "" {
			return q.OrderBy("rowid DESC").Limit(int64(limit)).All(&recs)
		}
		var anchor struct{ Rowid int64 }
		err := db.DB().Select("rowid").From(LogCollection).Where(dbx.HashExp{"channel": name, "id": after}).One(&anchor)
		if errors.Is(err, sql.ErrNoRows) {
			return errHistoryGap
		}
		if err != nil {
			return err
		}
		return q.AndWhere(dbx.NewExp("rowid > {:anchor}", dbx.Params{"anchor": anchor.Rowid})).
			OrderBy("rowid ASC").Limit(int64(limit + 1)).All(&recs)
	}
	var err error
	if after == "" {
		err = query(app)
	} else {
		err = app.RunInTransaction(query)
	}
	if err != nil {
		return page, err
	}
	if after == "" {
		// The initial window is the newest N, returned oldest first.
		for i, j := 0, len(recs)-1; i < j; i, j = i+1, j-1 {
			recs[i], recs[j] = recs[j], recs[i]
		}
	} else if len(recs) > limit {
		page.HasMore = true
		recs = recs[:limit]
	}
	for _, r := range recs {
		payload := json.RawMessage(r.GetString("payload"))
		page.Messages = append(page.Messages, Message{
			ID: r.Id, Channel: name, Event: r.GetString("event"), Payload: payload,
			Sender: r.GetString("sender"), Time: r.GetString("created"),
		})
		page.NextCursor = r.Id
	}
	return page, nil
}
