// Package inbox stores private app notifications in SQLite.
package inbox

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/router"
	"github.com/segz7448/novabase/tools/subscriptions"
)

const Topic = "novabase-inbox"
const endpoint = "/api/novabase/inbox"
const table = "_nb_app_inbox"

// BindOutbox installs a per-app callback that runs inside the notice transaction.
// It must persist intent only: no network or other irreversible work.
func BindOutbox(app core.App, fn func(core.App, string, string, Notice) error) {
	app.Store().Set("novabase.inbox.outbox", fn)
}

var idShape = regexp.MustCompile(`^[a-f0-9]{32}$`)
var keyShape = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,80}$`)
var kindShape = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,39}$`)
var errInput = errors.New("invalid inbox notification")
var errRecipient = errors.New("recipient must be an existing app auth record")
var errConflict = errors.New("this idempotency key was used with different content")

type recipient struct{ collection, id string }
type PublishInput struct {
	Collection string          `json:"collection"`
	Recipient  string          `json:"recipient"`
	Kind       string          `json:"kind"`
	Title      string          `json:"title"`
	Body       string          `json:"body"`
	Data       json.RawMessage `json:"data,omitempty"`
}
type Notice struct {
	Seq     int64           `db:"seq" json:"-"`
	ID      string          `db:"id" json:"id"`
	Kind    string          `db:"kind" json:"kind"`
	Title   string          `db:"title" json:"title"`
	Body    string          `db:"body" json:"body"`
	Raw     string          `db:"data" json:"-"`
	Data    json.RawMessage `db:"-" json:"data"`
	Created int64           `db:"created" json:"createdMs"`
	ReadMS  *int64          `db:"read_at" json:"readAtMs"`
}

const columns = "seq,id,kind,title,body,data,created,read_at"

func principal(r *core.Record) (recipient, bool) {
	if r == nil || r.IsSuperuser() || !r.Collection().IsAuth() {
		return recipient{}, false
	}
	return recipient{r.Collection().Id, r.Id}, true
}
func params(r recipient) dbx.Params { return dbx.Params{"c": r.collection, "r": r.id} }

func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_app_inbox (
   seq INTEGER PRIMARY KEY AUTOINCREMENT,id TEXT UNIQUE NOT NULL,auth TEXT NOT NULL,recipient TEXT NOT NULL,
   kind TEXT NOT NULL,title TEXT NOT NULL,body TEXT NOT NULL,data TEXT NOT NULL,created INTEGER NOT NULL,read_at INTEGER,
   dedupe TEXT, payload_hash TEXT NOT NULL, UNIQUE(auth,recipient,dedupe));
   CREATE INDEX IF NOT EXISTS idx_nb_inbox_recipient ON _nb_app_inbox(auth,recipient,seq DESC);
   CREATE INDEX IF NOT EXISTS idx_nb_inbox_unread ON _nb_app_inbox(auth,recipient,seq DESC) WHERE read_at IS NULL;`).Execute()
		return err
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET(endpoint, list).Bind(apis.RequireAuth())
		e.Router.PATCH(endpoint+"/{id}", setRead).Bind(apis.RequireAuth(), apis.BodyLimit(1024))
		e.Router.POST(endpoint+"/read-all", readAll).Bind(apis.RequireAuth())
		e.Router.POST(endpoint+"/publish", publishHTTP).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(24<<10))
		return e.Next()
	})
	app.OnRealtimeSubscribeRequest().Bind(&hook.Handler[*core.RealtimeSubscribeRequestEvent]{Priority: -9999, Func: func(e *core.RealtimeSubscribeRequestEvent) error {
		for _, s := range e.Subscriptions {
			t, _, _ := strings.Cut(s, "?")
			if t == Topic {
				if _, ok := principal(e.Auth); !ok {
					return e.ForbiddenError("Only app users can subscribe to their own inbox.", nil)
				}
			}
		}
		return e.Next()
	}})
	app.OnRealtimeMessageSend().Bind(&hook.Handler[*core.RealtimeMessageEvent]{Priority: -9999, Func: func(e *core.RealtimeMessageEvent) error {
		if e.Message.Name != Topic {
			return e.Next()
		}
		guard, ok := e.Message.Guard.(recipient)
		auth, _ := e.Client.Get(apis.RealtimeClientAuthKey).(*core.Record)
		actual, valid := principal(auth)
		if !ok || !valid || guard != actual || len(e.Client.Subscriptions(Topic+"?")) == 0 {
			return nil
		}
		return e.Next()
	}})
	app.OnRecordDelete().BindFunc(func(e *core.RecordEvent) error {
		who, ok := principal(e.Record)
		if !ok {
			return e.Next()
		}
		return e.App.RunInTransaction(func(tx core.App) error {
			previous := e.App
			e.App = tx
			defer func() { e.App = previous }()
			if err := e.Next(); err != nil {
				return err
			}
			_, err := tx.DB().NewQuery("DELETE FROM " + table + " WHERE auth={:c} AND recipient={:r}").Bind(params(who)).Execute()
			return err
		})
	})
}
func changed(app core.App, to recipient) {
	notify := func() {
		msg := subscriptions.Message{Name: Topic, Data: []byte(`{"changed":true}`), Guard: to}
		for _, client := range app.SubscriptionsBroker().Clients() {
			auth, _ := client.Get(apis.RealtimeClientAuthKey).(*core.Record)
			who, ok := principal(auth)
			if ok && who == to && !client.IsDiscarded() && len(client.Subscriptions(Topic+"?")) > 0 {
				func() {
					defer func() { _ = recover() }()
					select {
					case client.Channel() <- msg:
					default:
					}
				}()
			}
		}
	}
	if tx := app.TxInfo(); tx != nil {
		tx.OnComplete(func(err error) error {
			if err == nil {
				notify()
			}
			return nil
		})
		return
	}
	notify()
}

// Publish is for trusted server code; public app clients never supply a recipient.
// Use the same optional idempotency key to safely retry the same notice.
func Publish(app core.App, in PublishInput, key string) (id string, duplicate bool, err error) {
	in.Title = strings.TrimSpace(in.Title)
	if !kindShape.MatchString(in.Kind) || in.Title == "" || len(in.Title) > 180 || len(in.Body) > 8000 || len(in.Data) > 8192 || len(in.Recipient) > 100 || len(in.Collection) > 100 || (key != "" && !keyShape.MatchString(key)) {
		return "", false, errInput
	}
	if len(in.Data) == 0 {
		in.Data = json.RawMessage(`{}`)
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(in.Data, &object) != nil || object == nil {
		return "", false, errInput
	}
	var value any
	dec := json.NewDecoder(bytes.NewReader(in.Data))
	dec.UseNumber()
	if dec.Decode(&value) != nil {
		return "", false, errInput
	}
	compact, marshalErr := json.Marshal(value)
	if marshalErr != nil {
		return "", false, errInput
	}
	raw, _ := json.Marshal([]string{in.Kind, in.Title, in.Body, string(compact)})
	hash := sha256.Sum256(raw)
	sum := hex.EncodeToString(hash[:])
	var who recipient
	err = app.RunInTransaction(func(tx core.App) error {
		col, err := tx.FindCachedCollectionByNameOrId(in.Collection)
		if err != nil || !col.IsAuth() || col.Name == "_superusers" {
			return errRecipient
		}
		user, err := tx.FindRecordById(col.Id, in.Recipient)
		if err != nil {
			return errRecipient
		}
		var ok bool
		who, ok = principal(user)
		if !ok {
			return errRecipient
		}
		p := params(who)
		p["key"] = nil
		if key != "" {
			p["key"] = key
			var oldHash string
			err := tx.DB().NewQuery("SELECT id,payload_hash FROM "+table+" WHERE auth={:c} AND recipient={:r} AND dedupe={:key}").Bind(p).Row(&id, &oldHash)
			if err == nil {
				if oldHash != sum {
					return errConflict
				}
				duplicate = true
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		var stamp [16]byte
		if _, err = rand.Read(stamp[:]); err != nil {
			return err
		}
		id = hex.EncodeToString(stamp[:])
		p["id"] = id
		p["kind"] = in.Kind
		p["title"] = in.Title
		p["body"] = in.Body
		p["data"] = string(compact)
		p["created"] = time.Now().UnixMilli()
		p["hash"] = sum
		_, err = tx.DB().NewQuery("INSERT INTO " + table + "(id,auth,recipient,kind,title,body,data,created,dedupe,payload_hash) VALUES({:id},{:c},{:r},{:kind},{:title},{:body},{:data},{:created},{:key},{:hash})").Bind(p).Execute()
		if err != nil {
			return err
		}
		if fn, ok := tx.Store().Get("novabase.inbox.outbox").(func(core.App, string, string, Notice) error); ok {
			return fn(tx, who.collection, who.id, Notice{ID: id, Kind: in.Kind, Title: in.Title, Body: in.Body, Data: compact})
		}
		return nil
	})
	if err == nil && !duplicate {
		changed(app, who)
	}
	return
}
func publishHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var in PublishInput
	keys := e.Request.Header.Values("Idempotency-Key")
	if len(keys) > 1 || e.BindBody(&in) != nil {
		return e.BadRequestError("Invalid notification.", nil)
	}
	key := ""
	if len(keys) == 1 {
		key = keys[0]
		if key == "" {
			return e.BadRequestError("Invalid idempotency key.", nil)
		}
	}
	id, replayed, err := Publish(e.App, in, key)
	switch {
	case errors.Is(err, errInput):
		return e.BadRequestError(err.Error(), nil)
	case errors.Is(err, errRecipient):
		return e.NotFoundError(err.Error(), nil)
	case errors.Is(err, errConflict):
		return router.NewApiError(http.StatusConflict, err.Error(), nil)
	case err != nil:
		return e.InternalServerError("Could not publish notification.", nil)
	}
	status := http.StatusCreated
	if replayed {
		status = http.StatusOK
	}
	return e.JSON(status, map[string]any{"id": id, "replayed": replayed})
}
func scope(e *core.RequestEvent) (recipient, error) {
	e.Response.Header().Set("Cache-Control", "no-store")
	who, ok := principal(e.Auth)
	if !ok {
		return who, e.ForbiddenError("Reading the inbox requires an app user.", nil)
	}
	return who, nil
}
func list(e *core.RequestEvent) error {
	who, err := scope(e)
	if err != nil {
		return err
	}
	q := e.Request.URL.Query()
	limit := 20
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 100 {
			limit = n
		} else {
			return e.BadRequestError("limit must be 1–100.", nil)
		}
	}
	p := params(who)
	p["limit"] = limit + 1
	criteria := ""
	if q.Get("unread") == "1" {
		criteria += " AND read_at IS NULL"
	}
	cursor := q.Get("cursor")
	if cursor != "" && !idShape.MatchString(cursor) {
		return e.BadRequestError("Invalid inbox cursor.", nil)
	}
	if cursor != "" {
		criteria += " AND seq < (SELECT seq FROM " + table + " WHERE auth={:c} AND recipient={:r} AND id={:cursor})"
		p["cursor"] = cursor
	}
	var unread int64
	rows := []Notice{}
	err = e.App.RunInTransaction(func(tx core.App) error {
		if err := tx.DB().NewQuery("SELECT COUNT(*) FROM " + table + " WHERE auth={:c} AND recipient={:r} AND read_at IS NULL").Bind(params(who)).Row(&unread); err != nil {
			return err
		}
		return tx.DB().NewQuery("SELECT " + columns + " FROM " + table + " WHERE auth={:c} AND recipient={:r}" + criteria + " ORDER BY seq DESC LIMIT {:limit}").Bind(p).All(&rows)
	})
	if err != nil {
		return e.InternalServerError("Could not read inbox.", nil)
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = rows[len(rows)-1].ID
	}
	for i := range rows {
		rows[i].Data = json.RawMessage(rows[i].Raw)
	}
	return e.JSON(200, map[string]any{"items": rows, "unreadCount": unread, "nextCursor": next})
}
func setRead(e *core.RequestEvent) error {
	who, err := scope(e)
	if err != nil {
		return err
	}
	id := e.Request.PathValue("id")
	if !idShape.MatchString(id) {
		return e.NotFoundError("Notification not found.", nil)
	}
	var in struct {
		Read *bool `json:"read"`
	}
	if e.BindBody(&in) != nil || in.Read == nil {
		return e.BadRequestError("Supply a read boolean.", nil)
	}
	p := params(who)
	p["id"] = id
	p["now"] = time.Now().UnixMilli()
	expr := "NULL"
	if *in.Read {
		expr = "COALESCE(read_at,{:now})"
	}
	var read sql.NullInt64
	err = e.App.DB().NewQuery("UPDATE " + table + " SET read_at=" + expr + " WHERE auth={:c} AND recipient={:r} AND id={:id} RETURNING read_at").Bind(p).Row(&read)
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Notification not found.", nil)
	}
	if err != nil {
		return e.InternalServerError("Could not update notification.", nil)
	}
	changed(e.App, who)
	var value any
	if read.Valid {
		value = read.Int64
	}
	return e.JSON(200, map[string]any{"id": id, "readAtMs": value})
}
func readAll(e *core.RequestEvent) error {
	who, err := scope(e)
	if err != nil {
		return err
	}
	p := params(who)
	p["now"] = time.Now().UnixMilli()
	result, err := e.App.DB().NewQuery("UPDATE " + table + " SET read_at={:now} WHERE auth={:c} AND recipient={:r} AND read_at IS NULL").Bind(p).Execute()
	if err != nil {
		return e.InternalServerError("Could not update inbox.", nil)
	}
	count, _ := result.RowsAffected()
	if count > 0 {
		changed(e.App, who)
	}
	return e.JSON(200, map[string]any{"changed": count})
}
