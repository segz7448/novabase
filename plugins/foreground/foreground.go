// Package foreground serves consent-aware in-app campaigns. It never calls a
// push provider, writes inbox messages, or returns audience conditions to apps.
package foreground

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/security"
)

const Base = "/api/novabase/foreground"

var nameShape = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:-]{0,63}$`)
var requestShape = regexp.MustCompile(`^[A-Za-z0-9_-]{20,80}$`)

type content struct {
	Title string `db:"title" json:"title"`
	Body  string `db:"body" json:"body"`
	Link  string `db:"link" json:"link,omitempty"`
	Style string `db:"style" json:"style"`
}

type campaign struct {
	Content     content `json:"content" db:"-"`
	ID          string  `db:"id" json:"id"`
	Event       string  `db:"event" json:"event"`
	Conversion  string  `db:"conversion" json:"conversionEvent"`
	Collection  string  `db:"collection" json:"collection"`
	Audience    string  `db:"audience" json:"audienceRule"`
	Cap         int     `db:"cap" json:"cap"`
	Starts      int64   `db:"starts" json:"startsMs"`
	Ends        int64   `db:"ends" json:"endsMs"`
	Enabled     bool    `db:"enabled" json:"enabled"`
	Title       string  `db:"title" json:"-"`
	Body        string  `db:"body" json:"-"`
	Link        string  `db:"link" json:"-"`
	Style       string  `db:"style" json:"-"`
	Impressions int     `db:"impressions" json:"impressions"`
	Clicks      int     `db:"clicks" json:"clicks"`
	Conversions int     `db:"conversions" json:"conversions"`
}

const cols = "id,event,conversion,collection,audience,cap,starts,ends,enabled,title,body,link,style"

func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := e.App.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_foreground_campaigns(id TEXT PRIMARY KEY,event TEXT NOT NULL,conversion TEXT NOT NULL,collection TEXT NOT NULL,audience TEXT NOT NULL,cap INTEGER NOT NULL,starts INTEGER NOT NULL,ends INTEGER NOT NULL,enabled INTEGER NOT NULL,title TEXT NOT NULL,body TEXT NOT NULL,link TEXT NOT NULL,style TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS nb_foreground_event ON _nb_foreground_campaigns(event,collection,enabled);
 CREATE TABLE IF NOT EXISTS _nb_foreground_optout(actor TEXT PRIMARY KEY);
 CREATE TABLE IF NOT EXISTS _nb_foreground_serves(id TEXT PRIMARY KEY,campaign TEXT NOT NULL,actor TEXT NOT NULL,request TEXT NOT NULL,at INTEGER NOT NULL,impression INTEGER NOT NULL DEFAULT 0,clicked INTEGER NOT NULL DEFAULT 0,converted INTEGER NOT NULL DEFAULT 0,UNIQUE(actor,request));
 CREATE INDEX IF NOT EXISTS nb_foreground_actor ON _nb_foreground_serves(actor,campaign);
 CREATE INDEX IF NOT EXISTS nb_foreground_campaign ON _nb_foreground_serves(campaign,at);`).Execute()
		return err
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		g := e.Router.Group(Base)
		g.GET("/campaigns", list).Bind(apis.RequireSuperuserAuth())
		g.PUT("/campaigns/{id}", put).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(8<<10))
		g.PUT("/opt-out", optOut).Bind(apis.RequireAuth(), apis.BodyLimit(512))
		g.POST("/event", event).Bind(apis.RequireAuth(), apis.BodyLimit(1024))
		g.POST("/receipt/{id}", receipt).Bind(apis.RequireAuth(), apis.BodyLimit(512))
		return e.Next()
	})
}

func actor(r *core.Record) string { return r.Collection().Id + ":" + r.Id }
func contentOf(c campaign) content {
	return content{Title: c.Title, Body: c.Body, Link: c.Link, Style: c.Style}
}
func linkOK(raw string) bool {
	if raw == "" {
		return true
	}
	if len(raw) > 512 || strings.ContainsAny(raw, "\\\r\n\t") || strings.HasPrefix(raw, "//") {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.User == nil && (u.Scheme == "https" && u.Hostname() != "" || (u.Scheme == "" && u.Host == "" && strings.HasPrefix(raw, "/")))
}
func put(e *core.RequestEvent) error {
	var c campaign
	if e.BindBody(&c) != nil {
		return e.BadRequestError("Invalid campaign.", nil)
	}
	c.ID = e.Request.PathValue("id")
	if !nameShape.MatchString(c.ID) || !nameShape.MatchString(c.Event) || (c.Conversion != "" && (!nameShape.MatchString(c.Conversion) || c.Conversion == c.Event)) || len(c.Audience) > 2000 || c.Cap < 1 || c.Cap > 20 || c.Starts < 0 || c.Ends <= c.Starts || c.Ends-c.Starts > 90*24*60*60*1000 || len(c.Content.Title) < 1 || len(c.Content.Title) > 100 || len(c.Content.Body) < 1 || len(c.Content.Body) > 500 || !linkOK(c.Content.Link) || (c.Content.Style != "banner" && c.Content.Style != "card") {
		return e.BadRequestError("Check event names, campaign dates, cap and display details.", nil)
	}
	col, err := e.App.FindCachedCollectionByNameOrId(c.Collection)
	if err != nil || !col.IsAuth() || col.System {
		return e.BadRequestError("Choose an application auth collection.", nil)
	}
	c.Collection = col.Id
	args := dbx.Params{"id": c.ID, "ev": c.Event, "conv": c.Conversion, "col": c.Collection, "rule": strings.TrimSpace(c.Audience), "cap": c.Cap, "start": c.Starts, "end": c.Ends, "on": c.Enabled, "title": c.Content.Title, "body": c.Content.Body, "link": c.Content.Link, "style": c.Content.Style}
	err = e.App.RunInTransaction(func(tx core.App) error {
		var count int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_foreground_campaigns WHERE id!={:id}`).Bind(args).Row(&count); err != nil {
			return err
		}
		if count >= 100 {
			return e.BadRequestError("At most 100 campaigns are allowed.", nil)
		}
		_, err := tx.DB().NewQuery(`INSERT INTO _nb_foreground_campaigns VALUES({:id},{:ev},{:conv},{:col},{:rule},{:cap},{:start},{:end},{:on},{:title},{:body},{:link},{:style}) ON CONFLICT(id) DO UPDATE SET event=excluded.event,conversion=excluded.conversion,collection=excluded.collection,audience=excluded.audience,cap=excluded.cap,starts=excluded.starts,ends=excluded.ends,enabled=excluded.enabled,title=excluded.title,body=excluded.body,link=excluded.link,style=excluded.style`).Bind(args).Execute()
		return err
	})
	if err != nil {
		return err
	}
	return e.JSON(http.StatusOK, c)
}
func list(e *core.RequestEvent) error {
	rows := []campaign{}
	if err := e.App.DB().NewQuery(`SELECT ` + cols + `,COALESCE((SELECT sum(impression) FROM _nb_foreground_serves WHERE campaign=c.id),0) AS impressions,COALESCE((SELECT sum(clicked) FROM _nb_foreground_serves WHERE campaign=c.id),0) AS clicks,COALESCE((SELECT sum(converted) FROM _nb_foreground_serves WHERE campaign=c.id),0) AS conversions FROM _nb_foreground_campaigns c ORDER BY starts DESC,id`).All(&rows); err != nil {
		return err
	}
	for i := range rows {
		rows[i].Content = contentOf(rows[i])
	}
	return e.JSON(http.StatusOK, map[string]any{"items": rows})
}
func optOut(e *core.RequestEvent) error {
	var in struct {
		Off *bool `json:"optOut"`
	}
	if e.BindBody(&in) != nil || in.Off == nil {
		return e.BadRequestError("Supply optOut.", nil)
	}
	query := `DELETE FROM _nb_foreground_optout WHERE actor={:a}`
	if *in.Off {
		query = `INSERT OR IGNORE INTO _nb_foreground_optout VALUES({:a})`
	}
	if _, err := e.App.DB().NewQuery(query).Bind(dbx.Params{"a": actor(e.Auth)}).Execute(); err != nil {
		return err
	}
	return e.NoContent(http.StatusNoContent)
}
func opted(app core.App, a string) (bool, error) {
	var n int
	err := app.DB().NewQuery(`SELECT count(*) FROM _nb_foreground_optout WHERE actor={:a}`).Bind(dbx.Params{"a": a}).Row(&n)
	return n > 0, err
}
func allowed(app core.App, c campaign, r *core.Record) bool {
	if c.Collection != r.Collection().Id || r.IsSuperuser() {
		return false
	}
	if c.Audience == "" {
		return true
	}
	yes, err := app.CanAccessRecord(r, &core.RequestInfo{Auth: r, Method: http.MethodGet, Context: "foreground"}, &c.Audience)
	return err == nil && yes
}
func event(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var in struct {
		Event string `json:"event"`
		ID    string `json:"id"`
	}
	if e.BindBody(&in) != nil || !nameShape.MatchString(in.Event) || !requestShape.MatchString(in.ID) {
		return e.BadRequestError("Supply the foreground event and stable request ID.", nil)
	}
	var message any
	now := time.Now().UnixMilli()
	args := dbx.Params{"a": actor(e.Auth), "ev": in.Event, "req": in.ID, "col": e.Auth.Collection().Id, "now": now, "recent": now - int64((7 * 24 * time.Hour).Milliseconds())}
	err := e.App.RunInTransaction(func(tx core.App) error {
		off, err := opted(tx, args["a"].(string))
		if off || err != nil {
			return err
		}
		// Conversion is attributed once to the newest displayed token for each
		// campaign; private audience rules are still checked against current auth.
		candidates := []campaign{}
		if err = tx.DB().NewQuery(`SELECT ` + cols + ` FROM _nb_foreground_campaigns WHERE collection={:col} AND conversion={:ev} AND enabled=1`).Bind(args).All(&candidates); err != nil {
			return err
		}
		for _, c := range candidates {
			if !allowed(tx, c, e.Auth) {
				continue
			}
			args["c"] = c.ID
			if _, err = tx.DB().NewQuery(`UPDATE _nb_foreground_serves SET converted=1 WHERE id=(SELECT id FROM _nb_foreground_serves WHERE campaign={:c} AND actor={:a} AND impression=1 AND at>={:recent} ORDER BY at DESC,id DESC LIMIT 1)`).Bind(args).Execute(); err != nil {
				return err
			}
		}
		var prior struct {
			ID         string `db:"id"`
			Campaign   string `db:"campaign"`
			Impression bool   `db:"impression"`
		}
		err = tx.DB().NewQuery(`SELECT id,campaign,impression FROM _nb_foreground_serves WHERE actor={:a} AND request={:req}`).Bind(args).One(&prior)
		if err == nil && prior.Impression {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		rows := []campaign{}
		if err = tx.DB().NewQuery(`SELECT ` + cols + ` FROM _nb_foreground_campaigns WHERE event={:ev} AND collection={:col} AND enabled=1 AND starts<={:now} AND ends>{:now} ORDER BY starts DESC,id`).Bind(args).All(&rows); err != nil {
			return err
		}
		for _, c := range rows {
			if !allowed(tx, c, e.Auth) || (prior.ID != "" && prior.Campaign != c.ID) {
				continue
			}
			token := prior.ID
			if token == "" {
				args["c"] = c.ID
				var n int
				if err = tx.DB().NewQuery(`SELECT count(*) FROM _nb_foreground_serves WHERE campaign={:c} AND actor={:a}`).Bind(args).Row(&n); err != nil {
					return err
				}
				if n >= c.Cap {
					continue
				}
				token = security.RandomString(32)
				args["id"] = token
				if _, err = tx.DB().NewQuery(`INSERT INTO _nb_foreground_serves(id,campaign,actor,request,at) VALUES({:id},{:c},{:a},{:req},{:now})`).Bind(args).Execute(); err != nil {
					return err
				}
			}
			message = map[string]any{"receipt": token, "content": contentOf(c)}
			return nil
		}
		return nil
	})
	if err != nil {
		return err
	}
	return e.JSON(http.StatusOK, map[string]any{"message": message})
}
func receipt(e *core.RequestEvent) error {
	var in struct {
		Kind string `json:"kind"`
	}
	id := e.Request.PathValue("id")
	if e.BindBody(&in) != nil || !requestShape.MatchString(id) || (in.Kind != "impression" && in.Kind != "click") {
		return e.BadRequestError("Invalid foreground receipt.", nil)
	}
	changed := false
	err := e.App.RunInTransaction(func(tx core.App) error {
		a := actor(e.Auth)
		off, err := opted(tx, a)
		if off || err != nil {
			return err
		}
		q := `UPDATE _nb_foreground_serves SET impression=1 WHERE id={:id} AND actor={:a} AND at>={:cut}`
		if in.Kind == "click" {
			q = `UPDATE _nb_foreground_serves SET clicked=1 WHERE id={:id} AND actor={:a} AND impression=1 AND at>={:cut}`
		}
		r, err := tx.DB().NewQuery(q).Bind(dbx.Params{"id": id, "a": a, "cut": time.Now().Add(-7 * 24 * time.Hour).UnixMilli()}).Execute()
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		changed = n != 0
		return err
	})
	if err != nil {
		return err
	}
	if !changed {
		return e.NotFoundError("Receipt unavailable.", nil)
	}
	return e.NoContent(http.StatusNoContent)
}
