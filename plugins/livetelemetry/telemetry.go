// Package livetelemetry offers expiring opt-in debug sessions and short-window
// aggregate activity. Raw event props, account IDs, URLs and tokens are not sent to Studio streams.
package livetelemetry

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/router"
	"github.com/segz7448/novabase/tools/security"
	"github.com/segz7448/novabase/tools/subscriptions"
)

const Base = "/api/novabase/telemetry"
const prefix = "novabase-debug/"

var idShape = regexp.MustCompile(`^[A-Za-z0-9]{24}$`)
var tokenShape = regexp.MustCompile(`^[A-Za-z0-9]{48}$`)
var eventShape = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:-]{0,63}$`)
var full = errors.New("telemetry limit reached")

func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := e.App.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_debug_sessions(id TEXT PRIMARY KEY, digest TEXT NOT NULL UNIQUE, expires INTEGER NOT NULL);
  CREATE TABLE IF NOT EXISTS _nb_debug_events(seq INTEGER PRIMARY KEY AUTOINCREMENT, session TEXT NOT NULL, event TEXT NOT NULL, at INTEGER NOT NULL, FOREIGN KEY(session) REFERENCES _nb_debug_sessions(id) ON DELETE CASCADE);
  CREATE INDEX IF NOT EXISTS nb_debug_event ON _nb_debug_events(session,seq);`).Execute()
		return err
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		g := e.Router.Group(Base)
		g.POST("/sessions", create).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(512))
		g.DELETE("/sessions/{id}", remove).Bind(apis.RequireSuperuserAuth())
		g.GET("/sessions/{id}/events", events).Bind(apis.RequireSuperuserAuth(), apis.SkipSuccessActivityLog())
		g.GET("/activity", activity).Bind(apis.RequireSuperuserAuth(), apis.SkipSuccessActivityLog())
		g.POST("/debug", ingest).Bind(apis.BodyLimit(512))
		return e.Next()
	})
	app.OnRealtimeSubscribeRequest().Bind(&hook.Handler[*core.RealtimeSubscribeRequestEvent]{Priority: -9999, Func: func(e *core.RealtimeSubscribeRequestEvent) error {
		for _, sub := range e.Subscriptions {
			base, _, _ := strings.Cut(sub, "?")
			if _, ok := strings.CutPrefix(base, prefix); ok && !e.HasSuperuserAuth() {
				return e.ForbiddenError("Only Studio administrators can watch debug telemetry.", nil)
			}
		}
		return e.Next()
	}})
	app.OnRealtimeMessageSend().BindFunc(func(e *core.RealtimeMessageEvent) error {
		topic, _, _ := strings.Cut(e.Message.Name, "?")
		if _, ok := strings.CutPrefix(topic, prefix); ok {
			auth, _ := e.Client.Get(apis.RealtimeClientAuthKey).(*core.Record)
			if auth == nil || !auth.IsSuperuser() || len(e.Client.Subscriptions(topic+"?")) == 0 {
				return nil
			}
		}
		return e.Next()
	})
	app.Store().Set("livetelemetry.quiet.sweep", core.QuietDataCron(app, false, "__nbDebugTelemetry__", "* * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_debug_sessions)`, func() {
		if err := clean(app); err != nil {
			app.Logger().Warn("Debug telemetry cleanup failed", "error", err)
		}
	}))
}
func clean(app core.App) error {
	_, err := app.DB().NewQuery(`DELETE FROM _nb_debug_sessions WHERE expires<={:now}`).Bind(dbx.Params{"now": time.Now().UnixMilli()}).Execute()
	return err
}
func sum(token string) string { s := sha256.Sum256([]byte(token)); return hex.EncodeToString(s[:]) }
func create(e *core.RequestEvent) error {
	token, id := security.RandomString(48), security.RandomString(24)
	expires := time.Now().Add(15 * time.Minute).UnixMilli()
	err := e.App.RunInTransaction(func(tx core.App) error {
		if err := clean(tx); err != nil {
			return err
		}
		var n int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_debug_sessions`).Row(&n); err != nil {
			return err
		}
		if n >= 10 {
			return full
		}
		_, err := tx.DB().NewQuery(`INSERT INTO _nb_debug_sessions VALUES({:i},{:d},{:e})`).Bind(dbx.Params{"i": id, "d": sum(token), "e": expires}).Execute()
		return err
	})
	if errors.Is(err, full) {
		return router.NewApiError(429, "Too many active debug sessions.", nil)
	}
	if err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	if wake, ok := e.App.Store().Get("livetelemetry.quiet.sweep").(func()); ok {
		wake()
	}
	return e.JSON(201, map[string]any{"id": id, "token": token, "expiresMs": expires})
}
func remove(e *core.RequestEvent) error {
	if _, err := e.App.DB().NewQuery(`DELETE FROM _nb_debug_sessions WHERE id={:i}`).Bind(dbx.Params{"i": e.Request.PathValue("id")}).Execute(); err != nil {
		return err
	}
	return e.NoContent(204)
}

type debugEvent struct {
	Seq   int64  `db:"seq" json:"seq"`
	Event string `db:"event" json:"event"`
	At    int64  `db:"at" json:"atMs"`
}

func events(e *core.RequestEvent) error {
	id := e.Request.PathValue("id")
	if !idShape.MatchString(id) {
		return e.NotFoundError("Debug session not found.", nil)
	}
	args := dbx.Params{"i": id, "now": time.Now().UnixMilli()}
	rows := []debugEvent{}
	if err := e.App.DB().NewQuery(`SELECT seq,event,at FROM _nb_debug_events WHERE session=(SELECT id FROM _nb_debug_sessions WHERE id={:i} AND expires>{:now}) ORDER BY seq DESC LIMIT 100`).Bind(args).All(&rows); err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(200, map[string]any{"items": rows})
}
func ingest(e *core.RequestEvent) error {
	token := e.Request.Header.Get("X-NovaBase-Debug")
	if !tokenShape.MatchString(token) {
		return e.ForbiddenError("Debug session is invalid or expired.", nil)
	}
	var in struct {
		Event string `json:"event"`
	}
	if e.BindBody(&in) != nil || !eventShape.MatchString(in.Event) {
		return e.BadRequestError("Invalid test event name.", nil)
	}
	r := debugEvent{Event: in.Event, At: time.Now().UnixMilli()}
	var id string
	err := e.App.RunInTransaction(func(tx core.App) error {
		args := dbx.Params{"d": sum(token), "at": r.At, "e": r.Event}
		if err := tx.DB().NewQuery(`SELECT id FROM _nb_debug_sessions WHERE digest={:d} AND expires>{:at}`).Bind(args).Row(&id); err != nil {
			return err
		}
		args["i"] = id
		var n int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_debug_events WHERE session={:i}`).Bind(args).Row(&n); err != nil {
			return err
		}
		if n >= 500 {
			return full
		}
		return tx.DB().NewQuery(`INSERT INTO _nb_debug_events(session,event,at) VALUES({:i},{:e},{:at}) RETURNING seq`).Bind(args).Row(&r.Seq)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return e.ForbiddenError("Debug session is invalid or expired.", nil)
	}
	if errors.Is(err, full) {
		return router.NewApiError(429, "Debug session reached its event limit.", nil)
	}
	if err != nil {
		return err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("debug event: %w", err)
	}
	topic := prefix + id
	for _, c := range e.App.SubscriptionsBroker().Clients() {
		if len(c.Subscriptions(topic+"?")) > 0 {
			subscriptions.TrySend(c, subscriptions.Message{Name: topic, Data: raw})
		}
	}
	return e.NoContent(http.StatusNoContent)
}
func activity(e *core.RequestEvent) error {
	var out struct {
		Events   int `db:"events" json:"events"`
		Visitors int `db:"visitors" json:"visitors"`
	}
	now := time.Now().UTC()
	if err := e.App.DB().NewQuery(`SELECT count(*) AS events,count(DISTINCT did) AS visitors FROM _nb_analytics_events WHERE created>= {:cut}`).Bind(dbx.Params{"cut": now.Add(-5 * time.Minute).UnixMilli()}).One(&out); err != nil {
		return err
	}
	var crashes struct {
		Reports  int `db:"reports" json:"reports"`
		Reopened int `db:"reopened" json:"reopened"`
	}
	if err := e.App.DB().NewQuery(`SELECT COALESCE(sum(reports),0) AS reports,COALESCE(sum(regressions),0) AS reopened FROM _nb_crash_release_minutes WHERE minute>= {:cut}`).Bind(dbx.Params{"cut": now.Unix()/60 - 4}).One(&crashes); err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(200, map[string]any{"windowMinutes": 5, "analytics": out, "versionedCrashes": crashes, "asOfMs": now.UnixMilli()})
}
