// Package push delivers Web Push notifications straight from the single
// binary: RFC 8292 (VAPID) signed requests with RFC 8291 message encryption
// using the aes128gcm content coding (RFC 8188). Subscriptions live in
// SQLite, every send is tracked per attempt, and subscriptions a push
// service reports as gone are removed automatically. The private VAPID key
// is never exposed by any API.
package push

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"sync"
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
	StatusPending  = "pending"
	StatusAccepted = "accepted"
	StatusRetry    = "retry"
	StatusUnknown  = "unknown"
	StatusExpired  = "expired"
	StatusGone     = "gone"   // the push service says the subscription is dead; it was removed
	StatusFailed   = "failed" // gave up after the final attempt
)

var (
	idShape    = regexp.MustCompile(`^[a-f0-9]{32}$`)
	keyShape   = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,80}$`)
	topicShape = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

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
	VAPID      string `db:"vapid_key" json:"applicationServerKey"`
	Provider   string `db:"provider" json:"provider"`
}

const subColumns = "id,auth,recipient,endpoint,p256dh,secret,expiration,agent,created,updated,vapid_key,provider"

// Register binds the tables, routes, hourly expiry sweep and the app inbox
// integration. Import for side effects from the executable entry point.
func Register(app core.App) {
	app.Store().Set("novabase.push.http", makeEgress(app))
	app.Store().Set("novabase.push.dispatchLock", &sync.RWMutex{})
	app.OnBackupRestore().BindFunc(pauseForRestore)
	app.OnBackupCreate().BindFunc(func(e *core.BackupEvent) error { e.Exclude = append(e.Exclude, restorePauseFile); return e.Next() })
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
		if err != nil {
			return err
		}
		if err := initOutbox(app); err != nil {
			return err
		}
		if err := initCampaigns(app); err != nil {
			return err
		}
		if err := initProjects(app); err != nil {
			return err
		}
		if err := initAPNSSlots(app); err != nil {
			return err
		}
		configureProviders(app)
		return nil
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
		registerDeviceRoutes(e)
		registerCampaignRoutes(e)
		registerProjectRoutes(e)
		registerAPNSSlotRoutes(e)
		e.Router.GET("/nb-push-sw.js", serviceWorkerHTTP)
		if e.Server != nil {
			startWorker(e.App)
		}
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
			for _, tab := range []string{delTable, jobTable, deviceTable} {
				if _, err := tx.DB().NewQuery("DELETE FROM " + tab + " WHERE auth={:c} AND recipient={:r}").Bind(p).Execute(); err != nil {
					return err
				}
			}
			return nil
		})
	})
	// hourly sweep of subscriptions past their browser-declared expiration
	app.Store().Set("push.quiet.retention", core.QuietDataCron(app, false, "novabase-push-sweep", "17 * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_push_subscriptions WHERE expiration IS NOT NULL UNION ALL SELECT 1 FROM _nb_push_jobs)`, func() {
		sweepExpired(app)
		if err := sweepQueue(app); err != nil {
			app.Logger().Warn("push outbox sweep", "error", "storage operation failed")
		}
	}))
	inbox.BindOutbox(app, enqueueInbox)
}

func sweepExpired(app core.App) {
	now := time.Now().UnixMilli()
	_, _ = app.DB().NewQuery("DELETE FROM " + subsTable + " WHERE expiration IS NOT NULL AND expiration < {:now}").Bind(dbx.Params{"now": now}).Execute()
}

// Registration accepts only HTTPS public-service URLs. Outbound DNS and
// address enforcement happen again at connection time, with no redirects.
func validEndpoint(raw string) bool {
	if len(raw) == 0 || len(raw) > 1024 {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}

type subscribeInput struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	ExpirationTime       *int64 `json:"expirationTime"`
	ApplicationServerKey string `json:"applicationServerKey"`
	Provider             string `json:"provider"`
	AppID                string `json:"appId"`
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
	if in.Provider == "" {
		in.Provider = "web"
	}
	if in.Provider != "web" && (in.Provider != "unifiedpush" || in.ApplicationServerKey == "" || !allowedDistributor(in.Endpoint)) {
		return e.BadRequestError("UnifiedPush requires an approved HTTPS distributor and the negotiated VAPID key.", nil)
	}
	if !validAppBinding(e.App, in.AppID, who.collection, in.Provider) || !correctClientKey(e, in.AppID) {
		return e.BadRequestError("The messaging app does not match the account or transport.", nil)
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
	cfg, err := loadConfig(e.App)
	if err != nil {
		return e.InternalServerError("VAPID unavailable.", nil)
	}
	p["vapid"] = in.ApplicationServerKey
	p["provider"] = in.Provider
	p["appId"] = in.AppID
	p["cap"] = maxDevices
	current := cfg.pubB64
	projectID := ""
	if in.AppID != "" {
		m, err := loadMessagingApp(e.App, in.AppID)
		if err != nil {
			return e.BadRequestError("Messaging app unavailable.", nil)
		}
		projectID = m.Project
	}
	if projectID != "" {
		project, err := loadProject(e.App, projectID)
		if err != nil {
			return e.BadRequestError("Messaging project unavailable.", nil)
		}
		current = project.VAPID
		if in.ApplicationServerKey != current {
			var matches int
			p["project"] = project.ID
			if err := e.App.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM ` + subsTable + ` s JOIN _nb_push_vapid_keys k ON k.public=s.vapid_key
               WHERE s.auth={:c} AND s.recipient={:r} AND s.endpoint={:endpoint} AND s.app_id={:appId} AND k.owner_project={:project} AND s.vapid_key={:vapid})`).Bind(p).Row(&matches); err != nil || matches == 0 {
				return e.BadRequestError("Use the VAPID public key from this messaging project.", nil)
			}
		}
	} else if in.ApplicationServerKey != "" {
		if _, err := loadBoundConfig(e.App, in.ApplicationServerKey); err != nil {
			return e.BadRequestError("Unknown application server key.", nil)
		}
		var owned int
		if err := e.App.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM _nb_push_vapid_keys WHERE public={:vapid} AND owner_project!='')`).Bind(p).Row(&owned); err != nil || owned != 0 {
			return e.BadRequestError("That VAPID key belongs to a specific messaging project.", nil)
		}
	}
	p["now"] = now
	var sub Subscription
	// Old clients omit the key. Preserve an existing binding; after a rotation
	// never silently assign the new key to a previously registered endpoint.
	p["current"] = current
	err = e.App.DB().NewQuery(`INSERT INTO ` + subsTable + `(id,auth,recipient,endpoint,p256dh,secret,expiration,agent,created,updated,vapid_key,provider,app_id)
 SELECT {:id},{:c},{:r},{:endpoint},{:p256dh},{:secret},{:expiration},{:agent},{:now},{:now},COALESCE(NULLIF({:vapid},''),{:current}),{:provider},{:appId}
 WHERE EXISTS(SELECT 1 FROM ` + subsTable + ` WHERE endpoint={:endpoint} AND auth={:c} AND recipient={:r}) OR
 (SELECT count(*) FROM ` + subsTable + ` WHERE auth={:c} AND recipient={:r})<{:cap}
 ON CONFLICT(endpoint) DO UPDATE SET
 id=CASE WHEN auth != {:c} OR recipient != {:r} OR provider != {:provider} OR ({:appId}!='' AND app_id!={:appId}) OR p256dh != {:p256dh} OR secret != {:secret} OR ({:vapid} != '' AND vapid_key != {:vapid}) THEN {:id} ELSE id END,
 auth={:c},recipient={:r},provider={:provider},app_id=CASE WHEN auth!={:c} OR recipient!={:r} OR provider!={:provider} THEN {:appId} ELSE COALESCE(NULLIF({:appId},''),app_id) END,p256dh={:p256dh},secret={:secret},expiration={:expiration},agent={:agent},updated={:now},
 vapid_key=COALESCE(NULLIF({:vapid},''),NULLIF(vapid_key,''),{:current})
 WHERE p256dh={:p256dh} AND secret={:secret}
 RETURNING ` + subColumns).Bind(p).One(&sub)
	if errors.Is(err, sql.ErrNoRows) {
		return router.NewApiError(http.StatusConflict, "Registration limit reached or the endpoint belongs to different encryption keys.", nil)
	}
	if err != nil {
		return e.InternalServerError("Could not save the subscription.", nil)
	}
	wakeRetention(e.App)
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
	lock := dispatchLock(e.App)
	lock.RLock()
	defer lock.RUnlock()
	if dispatchPaused(e.App) {
		return router.NewApiError(http.StatusServiceUnavailable, "Push dispatch is paused.", nil)
	}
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
	if sub.Provider == "unifiedpush" && !allowedDistributor(sub.Endpoint) {
		return e.BadRequestError("UnifiedPush distributor is not enabled.", nil)
	}
	cfg, err := loadBoundConfig(e.App, sub.VAPID)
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
	result := postWeb(e.Request.Context(), egress(e.App), cfg, sub, payload, SendOptions{TTL: 300, Urgency: "high"})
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
		if s != "sending" && s != StatusAccepted && s != StatusGone && s != StatusFailed && s != StatusPending && s != StatusRetry && s != StatusUnknown && s != StatusExpired {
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
