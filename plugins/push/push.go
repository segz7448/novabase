// Package push delivers Web Push notifications straight from the single
// binary: RFC 8292 (VAPID) signed requests with RFC 8291 message encryption
// using the aes128gcm content coding (RFC 8188). Subscriptions live in
// SQLite, every send is tracked per attempt, and subscriptions a push
// service reports as gone are removed automatically. The private VAPID key
// is never exposed by any API.
package push

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/inbox"
	"github.com/segz7448/novabase/tools/router"
)

// Base is the URL prefix of every web push route.
const Base = "/api/novabase/push"

const (
	subsTable = "_nb_push_subscriptions"
	delTable  = "_nb_push_deliveries"
	cfgTable  = "_nb_push_config"
)

// Delivery row states.
const (
	StatusPending   = "pending"
	StatusDelivered = "delivered"
	StatusGone      = "gone"   // the push service says the subscription is dead; it was removed
	StatusFailed    = "failed" // gave up after the final attempt
)

var (
	idShape    = regexp.MustCompile(`^[a-f0-9]{32}$`)
	keyShape   = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,80}$`)
	topicShape = regexp.MustCompile(`^[!-~]{1,32}$`)

	errInput     = errors.New("invalid push subscription")
	errSend      = errors.New("invalid push message")
	errConflict  = errors.New("this idempotency key was used with different content")
	errRecipient = errors.New("recipient must be an existing app auth record")
)

var urgencies = map[string]bool{"very-low": true, "low": true, "normal": true, "high": true}

type user struct{ collection, id string }

func principal(r *core.Record) (user, bool) {
	if r == nil || r.IsSuperuser() || !r.Collection().IsAuth() {
		return user{}, false
	}
	return user{r.Collection().Id, r.Id}, true
}

func params(u user) dbx.Params { return dbx.Params{"c": u.collection, "r": u.id} }

// Subscription is one browser push subscription owned by one app auth record.
// The p256dh and auth secrets are never returned by the API.
type Subscription struct {
	ID         string `db:"id" json:"id"`
	Auth       string `db:"auth" json:"-"`
	Recipient  string `db:"recipient" json:"recipient"`
	Endpoint   string `db:"endpoint" json:"endpoint"`
	P256dh     string `db:"p256dh" json:"-"`
	Secret     string `db:"secret" json:"-"`
	Expiration *int64 `db:"expiration" json:"expirationMs"`
	Agent      string `db:"agent" json:"agent"`
	Created    int64  `db:"created" json:"createdMs"`
	Updated    int64  `db:"updated" json:"updatedMs"`
}

const subColumns = "id,auth,recipient,endpoint,p256dh,secret,expiration,agent,created,updated"

// Register binds the tables, routes, hourly expiry sweep and the app inbox
// integration. Import for side effects from the executable entry point.
func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_push_subscriptions (
   id TEXT PRIMARY KEY,auth TEXT NOT NULL,recipient TEXT NOT NULL,endpoint TEXT UNIQUE NOT NULL,
   p256dh TEXT NOT NULL,secret TEXT NOT NULL,expiration INTEGER,agent TEXT NOT NULL DEFAULT '',
   created INTEGER NOT NULL,updated INTEGER NOT NULL);
   CREATE INDEX IF NOT EXISTS idx_nb_push_sub_user ON _nb_push_subscriptions(auth,recipient);
   CREATE INDEX IF NOT EXISTS idx_nb_push_sub_exp ON _nb_push_subscriptions(expiration) WHERE expiration IS NOT NULL;
   CREATE TABLE IF NOT EXISTS _nb_push_deliveries (
   seq INTEGER PRIMARY KEY AUTOINCREMENT,id TEXT UNIQUE NOT NULL,auth TEXT NOT NULL,recipient TEXT NOT NULL,
   subscription TEXT NOT NULL,endpoint TEXT NOT NULL,title TEXT NOT NULL,status TEXT NOT NULL,
   http_status INTEGER,error TEXT NOT NULL DEFAULT '',attempts INTEGER NOT NULL DEFAULT 0,
   created INTEGER NOT NULL,completed INTEGER,dedupe TEXT,payload_hash TEXT NOT NULL,
   UNIQUE(auth,recipient,dedupe));
   CREATE INDEX IF NOT EXISTS idx_nb_push_del_user ON _nb_push_deliveries(auth,recipient,seq DESC);
   CREATE INDEX IF NOT EXISTS idx_nb_push_del_status ON _nb_push_deliveries(status,seq DESC);
   CREATE TABLE IF NOT EXISTS _nb_push_config (
   id INTEGER PRIMARY KEY CHECK (id=1),vapid_private TEXT NOT NULL,vapid_public TEXT NOT NULL,created INTEGER NOT NULL);`).Execute()
		return err
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET(Base+"/vapid-key", vapidKeyHTTP)
		e.Router.POST(Base+"/vapid/rotate", rotateHTTP).Bind(apis.RequireSuperuserAuth())
		e.Router.GET(Base+"/subscriptions", listSubs).Bind(apis.RequireAuth())
		e.Router.POST(Base+"/subscriptions", subscribeHTTP).Bind(apis.RequireAuth(), apis.BodyLimit(8<<10))
		e.Router.DELETE(Base+"/subscriptions", unsubscribeByEndpoint).Bind(apis.RequireAuth(), apis.BodyLimit(1024))
		e.Router.DELETE(Base+"/subscriptions/{id}", unsubscribeHTTP).Bind(apis.RequireAuth())
		e.Router.POST(Base+"/send", sendHTTP).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(24<<10))
		e.Router.POST(Base+"/test", testHTTP).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		e.Router.GET(Base+"/deliveries", listDeliveries).Bind(apis.RequireSuperuserAuth())
		e.Router.GET("/nb-push-sw.js", serviceWorkerHTTP)
		return e.Next()
	})
	// removing an app user removes their subscriptions and delivery history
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
			p := params(who)
			if _, err := tx.DB().NewQuery("DELETE FROM " + subsTable + " WHERE auth={:c} AND recipient={:r}").Bind(p).Execute(); err != nil {
				return err
			}
			_, err := tx.DB().NewQuery("DELETE FROM " + delTable + " WHERE auth={:c} AND recipient={:r}").Bind(p).Execute()
			return err
		})
	})
	// hourly sweep of subscriptions past their browser-declared expiration
	app.Cron().MustAdd("novabase-push-sweep", "17 * * * *", func() { sweepExpired(app) })
	// every durable app inbox notice also reaches the user's devices; set
	// data.push to false on a notice to keep it inbox-only
	inbox.OnNotice = func(a core.App, collection, recipient string, n inbox.Notice) {
		go func() {
			defer func() { _ = recover() }()
			notifyInbox(a, collection, recipient, n)
		}()
	}
}

func sweepExpired(app core.App) {
	now := time.Now().UnixMilli()
	_, _ = app.DB().NewQuery("DELETE FROM " + subsTable + " WHERE expiration IS NOT NULL AND expiration < {:now}").Bind(dbx.Params{"now": now}).Execute()
}

// validEndpoint requires https, except loopback http so local fixtures and
// tests can stand up a mock push service.
func validEndpoint(raw string) bool {
	if len(raw) == 0 || len(raw) > 1024 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	h := u.Hostname()
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasSuffix(h, ".localhost")
}

type subscribeInput struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	ExpirationTime *int64 `json:"expirationTime"`
}

func (in *subscribeInput) validate() (pub []byte, secret []byte, err error) {
	if !validEndpoint(in.Endpoint) {
		return nil, nil, errInput
	}
	pub, err = base64.RawURLEncoding.DecodeString(in.Keys.P256dh)
	if err != nil || len(pub) != 65 || pub[0] != 4 {
		return nil, nil, errInput
	}
	if _, err = parsePublic(pub); err != nil {
		return nil, nil, errInput
	}
	secret, err = base64.RawURLEncoding.DecodeString(in.Keys.Auth)
	if err != nil || len(secret) < 12 || len(secret) > 64 {
		return nil, nil, errInput
	}
	if in.ExpirationTime != nil && *in.ExpirationTime <= 0 {
		in.ExpirationTime = nil
	}
	return pub, secret, nil
}

// subscribeHTTP registers or refreshes the caller's subscription. Upsert is
// keyed on the endpoint: a browser that moved between accounts rebinds the
// endpoint to the currently authenticated user.
func subscribeHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	who, ok := principal(e.Auth)
	if !ok {
		return e.ForbiddenError("Only app users can register push subscriptions.", nil)
	}
	var in subscribeInput
	if err := e.BindBody(&in); err != nil {
		return e.BadRequestError("Invalid push subscription.", nil)
	}
	if _, _, err := in.validate(); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	agent := e.Request.UserAgent()
	if len(agent) > 300 {
		agent = agent[:300]
	}
	now := time.Now().UnixMilli()
	var stamp [16]byte
	if _, err := rand.Read(stamp[:]); err != nil {
		return e.InternalServerError("Could not save the subscription: "+err.Error(), nil)
	}
	p := params(who)
	p["id"] = hex.EncodeToString(stamp[:])
	p["endpoint"] = in.Endpoint
	p["p256dh"] = in.Keys.P256dh
	p["secret"] = in.Keys.Auth
	p["expiration"] = in.ExpirationTime
	p["agent"] = agent
	p["now"] = now
	var sub Subscription
	err := e.App.DB().NewQuery(`INSERT INTO ` + subsTable + `(id,auth,recipient,endpoint,p256dh,secret,expiration,agent,created,updated)
  VALUES({:id},{:c},{:r},{:endpoint},{:p256dh},{:secret},{:expiration},{:agent},{:now},{:now})
  ON CONFLICT(endpoint) DO UPDATE SET auth={:c},recipient={:r},p256dh={:p256dh},secret={:secret},
   expiration={:expiration},agent={:agent},updated={:now}
  RETURNING ` + subColumns).Bind(p).One(&sub)
	if err != nil {
		return e.InternalServerError("Could not save the subscription.", nil)
	}
	return e.JSON(http.StatusOK, map[string]any{"id": sub.ID, "subscription": sub})
}

func listSubs(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	q := e.Request.URL.Query()
	criteria := ""
	p := dbx.Params{}
	if e.Auth != nil && e.Auth.IsSuperuser() {
		if col := q.Get("collection"); col != "" {
			criteria += " AND auth={:fc}"
			p["fc"] = col
		}
		if rec := q.Get("recipient"); rec != "" {
			criteria += " AND recipient={:fr}"
			p["fr"] = rec
		}
	} else if who, ok := principal(e.Auth); ok {
		criteria += " AND auth={:c} AND recipient={:r}"
		for k, v := range params(who) {
			p[k] = v
		}
	} else {
		return e.ForbiddenError("Listing subscriptions requires an app user.", nil)
	}
	rows := []Subscription{}
	err := e.App.DB().NewQuery("SELECT " + subColumns + " FROM " + subsTable + " WHERE 1=1" + criteria + " ORDER BY created DESC LIMIT 200").Bind(p).All(&rows)
	if err != nil {
		return e.InternalServerError("Could not list subscriptions.", nil)
	}
	return e.JSON(200, map[string]any{"items": rows})
}

func removeSub(e *core.RequestEvent, criteria string, p dbx.Params) error {
	if e.Auth != nil && !e.Auth.IsSuperuser() {
		who, ok := principal(e.Auth)
		if !ok {
			return e.ForbiddenError("Only app users can remove their own subscriptions.", nil)
		}
		criteria += " AND auth={:c} AND recipient={:r}"
		for k, v := range params(who) {
			p[k] = v
		}
	}
	result, err := e.App.DB().NewQuery("DELETE FROM " + subsTable + " WHERE " + criteria).Bind(p).Execute()
	if err != nil {
		return e.InternalServerError("Could not remove the subscription.", nil)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return e.NotFoundError("Subscription not found.", nil)
	}
	return e.NoContent(http.StatusNoContent)
}

func unsubscribeHTTP(e *core.RequestEvent) error {
	id := e.Request.PathValue("id")
	if !idShape.MatchString(id) {
		return e.NotFoundError("Subscription not found.", nil)
	}
	return removeSub(e, "id={:id}", dbx.Params{"id": id})
}

// unsubscribeByEndpoint lets a client remove its own subscription while
// holding only the browser endpoint, the value PushSubscription exposes.
func unsubscribeByEndpoint(e *core.RequestEvent) error {
	endpoint := e.Request.URL.Query().Get("endpoint")
	if !validEndpoint(endpoint) {
		return e.BadRequestError("Pass a valid endpoint.", nil)
	}
	return removeSub(e, "endpoint={:endpoint}", dbx.Params{"endpoint": endpoint})
}

// notifyInbox forwards a durable app inbox notice to the recipient's
// devices. Notices with data.push set to false stay inbox-only.
func notifyInbox(app core.App, collection, recipient string, n inbox.Notice) {
	var data map[string]json.RawMessage
	if err := json.Unmarshal(n.Data, &data); err != nil {
		return
	}
	if raw, ok := data["push"]; ok && string(raw) == "false" {
		return
	}
	in := SendInput{
		Collection: collection,
		Recipient:  recipient,
		Title:      n.Title,
		Body:       n.Body,
		Tag:        "inbox-" + n.ID,
		Data:       n.Data,
	}
	if raw, ok := data["url"]; ok {
		var u string
		if json.Unmarshal(raw, &u) == nil {
			in.URL = u
		}
	}
	// the notice id namespaces the dedupe key so a crashed send can be
	// retried without double delivery
	_, _ = Send(app, in, "inbox:"+n.ID)
}

// resolveRecipient confirms the target is an existing app auth record,
// mirroring the inbox publisher rules.
func resolveRecipient(app core.App, collection, id string) (user, error) {
	col, err := app.FindCachedCollectionByNameOrId(collection)
	if err != nil || !col.IsAuth() || col.Name == "_superusers" {
		return user{}, errRecipient
	}
	rec, err := app.FindRecordById(col.Id, id)
	if err != nil {
		return user{}, errRecipient
	}
	who, ok := principal(rec)
	if !ok {
		return user{}, errRecipient
	}
	return who, nil
}

func sendHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var in SendInput
	keys := e.Request.Header.Values("Idempotency-Key")
	if len(keys) > 1 || e.BindBody(&in) != nil {
		return e.BadRequestError("Invalid push message.", nil)
	}
	key := ""
	if len(keys) == 1 {
		key = keys[0]
		if key == "" {
			return e.BadRequestError("Invalid idempotency key.", nil)
		}
	}
	summary, err := Send(e.App, in, key)
	switch {
	case errors.Is(err, errSend):
		return e.BadRequestError(err.Error(), nil)
	case errors.Is(err, errRecipient):
		return e.NotFoundError(err.Error(), nil)
	case errors.Is(err, errConflict):
		return router.NewApiError(http.StatusConflict, err.Error(), nil)
	case err != nil:
		return e.InternalServerError("Could not send the notification.", nil)
	}
	status := http.StatusCreated
	if summary.Replayed {
		status = http.StatusOK
	}
	return e.JSON(status, summary)
}

// testHTTP sends a fixed test notification to one stored subscription, used
// by the Studio screen to prove a device is reachable.
func testHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var in struct {
		Subscription string `json:"subscription"`
	}
	if e.BindBody(&in) != nil || !idShape.MatchString(in.Subscription) {
		return e.BadRequestError("Pass a subscription id.", nil)
	}
	var sub Subscription
	if err := e.App.DB().NewQuery("SELECT " + subColumns + " FROM " + subsTable + " WHERE id={:id}").Bind(dbx.Params{"id": in.Subscription}).One(&sub); err != nil {
		return e.NotFoundError("Subscription not found.", nil)
	}
	cfg, err := loadConfig(e.App)
	if err != nil {
		return e.InternalServerError("VAPID keys are not available.", nil)
	}
	payload, _ := json.Marshal(map[string]any{
		"title": "NovaBase",
		"body":  "Test notification from Studio.",
		"tag":   "nb-test-" + sub.ID,
		"url":   "/",
		"data":  map[string]any{"test": true},
	})
	result := deliver(e.App, cfg, sub, payload, SendOptions{TTL: 300, Urgency: "high"})
	return e.JSON(200, result)
}

func listDeliveries(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	q := e.Request.URL.Query()
	limit := 20
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 100 {
			limit = n
		} else {
			return e.BadRequestError("limit must be 1-100.", nil)
		}
	}
	p := dbx.Params{"limit": limit + 1}
	criteria := ""
	if s := q.Get("status"); s != "" {
		if s != StatusDelivered && s != StatusGone && s != StatusFailed && s != StatusPending {
			return e.BadRequestError("Unknown status filter.", nil)
		}
		criteria += " AND status={:status}"
		p["status"] = s
	}
	if r := q.Get("recipient"); r != "" {
		criteria += " AND recipient={:fr}"
		p["fr"] = r
	}
	if cursor := q.Get("cursor"); cursor != "" {
		n, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil {
			return e.BadRequestError("Invalid deliveries cursor.", nil)
		}
		criteria += " AND seq<{:cursor}"
		p["cursor"] = n
	}
	rows := []Delivery{}
	err := e.App.DB().NewQuery("SELECT " + delColumns + " FROM " + delTable + " WHERE 1=1" + criteria + " ORDER BY seq DESC LIMIT {:limit}").Bind(p).All(&rows)
	if err != nil {
		return e.InternalServerError("Could not list deliveries.", nil)
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = strconv.FormatInt(rows[len(rows)-1].Seq, 10)
	}
	return e.JSON(200, map[string]any{"items": rows, "nextCursor": next})
}
