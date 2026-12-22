// Package analytics is privacy-friendly product analytics: apps capture
// events with an anonymous distinct id, and Studio shows daily visitors,
// top events and pages, ordered funnels, and weekly retention. No cookies,
// no IP storage, no third party: one table in the primary SQLite database.
package analytics

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
)

// Base is the URL prefix of every analytics route.
const Base = "/api/novabase/analytics"

const table = "_nb_analytics_events"

const (
	eventRate = 60 // events per IP per minute
	keepDays  = 90 // raw event retention
	maxSteps  = 4
	maxRange  = 92 // days of history per query
)

var (
	eventShape = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:-]{0,63}$`)
	didShape   = regexp.MustCompile(`^[A-Za-z0-9_.:-]{8,80}$`)
	errInput   = errors.New("invalid analytics event")
)

// Event is one captured analytics event.
type Event struct {
	Seq     int64           `db:"seq" json:"-"`
	Event   string          `db:"event" json:"event"`
	DID     string          `db:"did" json:"-"`
	UID     string          `db:"uid" json:"-"`
	URL     string          `db:"url" json:"url"`
	Raw     string          `db:"props" json:"-"`
	Props   json.RawMessage `db:"-" json:"props"`
	Created int64           `db:"created" json:"createdMs"`
}

// Register binds the table, routes and the daily retention sweep.
func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_analytics_events (
   seq INTEGER PRIMARY KEY AUTOINCREMENT,event TEXT NOT NULL,did TEXT NOT NULL,
   uid TEXT NOT NULL DEFAULT '',url TEXT NOT NULL DEFAULT '',props TEXT NOT NULL DEFAULT '{}',
   created INTEGER NOT NULL);
   CREATE INDEX IF NOT EXISTS idx_nb_an_event ON _nb_analytics_events(event,created);
   CREATE INDEX IF NOT EXISTS idx_nb_an_did ON _nb_analytics_events(did,created);
   CREATE INDEX IF NOT EXISTS idx_nb_an_created ON _nb_analytics_events(created);`).Execute()
		return err
	})
	limiter := &ipLimiter{hits: map[string][]int64{}}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST(Base+"/event", eventHTTP(limiter)).Bind(apis.BodyLimit(8 << 10))
		e.Router.GET(Base+"/overview", overviewHTTP).Bind(apis.RequireSuperuserAuth())
		e.Router.POST(Base+"/funnel", funnelHTTP).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		e.Router.GET(Base+"/retention", retentionHTTP).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})
	app.Store().Set("analytics.quiet.retention", core.QuietDataCron(app, false, "novabase-analytics-sweep", "41 * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_analytics_events)`, func() {
		cut := time.Now().AddDate(0, 0, -keepDays).UnixMilli()
		_, _ = app.DB().NewQuery("DELETE FROM " + table + " WHERE created<{:cut}").Bind(dbx.Params{"cut": cut}).Execute()
	}))
}

type ipLimiter struct {
	mu   sync.Mutex
	hits map[string][]int64
}

func (l *ipLimiter) allow(ip string) bool {
	now := time.Now().UnixMilli()
	cut := now - 60_000
	l.mu.Lock()
	defer l.mu.Unlock()
	keep := l.hits[ip][:0]
	for _, t := range l.hits[ip] {
		if t > cut {
			keep = append(keep, t)
		}
	}
	if len(keep) >= eventRate {
		l.hits[ip] = keep
		return false
	}
	l.hits[ip] = append(keep, now)
	if len(l.hits) > 10000 {
		for k, v := range l.hits {
			if len(v) == 0 {
				delete(l.hits, k)
			}
		}
	}
	return true
}

type eventInput struct {
	Event string          `json:"event"`
	DID   string          `json:"distinctId"`
	URL   string          `json:"url"`
	Props json.RawMessage `json:"props"`
}

func (in *eventInput) validate() error {
	if !eventShape.MatchString(in.Event) || !didShape.MatchString(in.DID) || len(in.URL) > 300 || len(in.Props) > 4096 {
		return errInput
	}
	if len(in.Props) > 0 {
		var object map[string]json.RawMessage
		if json.Unmarshal(in.Props, &object) != nil || object == nil {
			return errInput
		}
	} else {
		in.Props = json.RawMessage(`{}`)
	}
	return nil
}

// Track stores one event; the caller's app user id is attached when the
// request carries a valid app user token.
func Track(app core.App, in eventInput, uid string) error {
	if in.validate() != nil {
		return errInput
	}
	p := dbx.Params{
		"event": in.Event, "did": in.DID, "uid": uid, "url": in.URL,
		"props": string(in.Props), "now": time.Now().UnixMilli(),
	}
	_, err := app.DB().NewQuery("INSERT INTO " + table + "(event,did,uid,url,props,created) VALUES({:event},{:did},{:uid},{:url},{:props},{:now})").Bind(p).Execute()
	return err
}

func eventHTTP(limiter *ipLimiter) func(e *core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		e.Response.Header().Set("Cache-Control", "no-store")
		if !limiter.allow(e.RealIP()) {
			return router.NewApiError(http.StatusTooManyRequests, "Too many events from this address.", nil)
		}
		var in eventInput
		if e.BindBody(&in) != nil {
			return e.BadRequestError("Invalid analytics event.", nil)
		}
		uid := ""
		if e.Auth != nil && !e.Auth.IsSuperuser() && e.Auth.Collection().IsAuth() {
			uid = e.Auth.Id
		}
		if err := Track(e.App, in, uid); err != nil {
			return e.BadRequestError("Invalid analytics event.", nil)
		}
		if wake, ok := e.App.Store().Get("analytics.quiet.retention").(func()); ok {
			wake()
		}
		return e.JSON(http.StatusCreated, map[string]any{"tracked": true})
	}
}

func sinceFor(days int) int64 {
	return time.Now().AddDate(0, 0, -days).UnixMilli()
}

// DayCount is one day's totals.
type DayCount struct {
	Day      string `json:"day"`
	Events   int    `json:"events"`
	Visitors int    `json:"visitors"`
}

// NameCount ranks one event name or page.
type NameCount struct {
	Name     string `json:"name"`
	Events   int    `json:"events"`
	Visitors int    `json:"visitors,omitempty"`
}

func overviewHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	days := 14
	if v := e.Request.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxRange {
			return e.BadRequestError("days must be 1-92.", nil)
		}
		days = n
	}
	since := sinceFor(days)
	p := dbx.Params{"since": since}
	daily := []DayCount{}
	rows := []struct {
		Day      string `db:"day"`
		Events   int    `db:"events"`
		Visitors int    `db:"visitors"`
	}{}
	err := e.App.DB().NewQuery(`SELECT date(created/1000,'unixepoch') AS day, count(*) AS events, count(DISTINCT did) AS visitors
  FROM ` + table + ` WHERE created>={:since} GROUP BY day ORDER BY day`).Bind(p).All(&rows)
	if err != nil {
		return e.InternalServerError("Could not read analytics.", nil)
	}
	for _, r := range rows {
		daily = append(daily, DayCount(r))
	}
	topEvents := []NameCount{}
	te := []struct {
		Name   string `db:"event"`
		Events int    `db:"n"`
	}{}
	if err := e.App.DB().NewQuery("SELECT event, count(*) AS n FROM " + table + " WHERE created>={:since} GROUP BY event ORDER BY n DESC LIMIT 10").Bind(p).All(&te); err != nil {
		return e.InternalServerError("Could not read analytics.", nil)
	}
	for _, r := range te {
		topEvents = append(topEvents, NameCount{Name: r.Name, Events: r.Events})
	}
	topPages := []NameCount{}
	tp := []struct {
		Name     string `db:"url"`
		Events   int    `db:"n"`
		Visitors int    `db:"v"`
	}{}
	if err := e.App.DB().NewQuery(`SELECT url, count(*) AS n, count(DISTINCT did) AS v FROM ` + table + `
  WHERE created>={:since} AND url!='' GROUP BY url ORDER BY n DESC LIMIT 10`).Bind(p).All(&tp); err != nil {
		return e.InternalServerError("Could not read analytics.", nil)
	}
	for _, r := range tp {
		topPages = append(topPages, NameCount{Name: r.Name, Events: r.Events, Visitors: r.Visitors})
	}
	var visitors int
	_ = e.App.DB().NewQuery("SELECT count(DISTINCT did) FROM " + table + " WHERE created>={:since}").Bind(p).Row(&visitors)
	return e.JSON(200, map[string]any{
		"days": daily, "topEvents": topEvents, "topPages": topPages, "visitors": visitors,
	})
}

type funnelInput struct {
	Steps []string `json:"steps"`
	Days  int      `json:"days"`
}

// funnelHTTP counts distinct visitors that completed each step in order:
// a step counts a visitor only when its event happened after that visitor's
// first occurrence of the previous step.
func funnelHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var in funnelInput
	if e.BindBody(&in) != nil || len(in.Steps) < 2 || len(in.Steps) > maxSteps {
		return e.BadRequestError("Pass 2-4 ordered step event names.", nil)
	}
	for _, s := range in.Steps {
		if !eventShape.MatchString(s) {
			return e.BadRequestError("Invalid step event name.", nil)
		}
	}
	if in.Days < 1 || in.Days > maxRange {
		in.Days = 30
	}
	since := sinceFor(in.Days)
	counts := []int{}
	prev := ""
	for i, step := range in.Steps {
		var n int
		var err error
		if i == 0 {
			err = e.App.DB().NewQuery("SELECT count(DISTINCT did) FROM " + table + " WHERE event={:ev} AND created>={:since}").
				Bind(dbx.Params{"ev": step, "since": since}).Row(&n)
		} else {
			err = e.App.DB().NewQuery(`SELECT count(DISTINCT e.did) FROM ` + table + ` e
   WHERE e.event={:ev} AND e.created>={:since}
     AND e.created >= (SELECT MIN(created) FROM ` + table + ` WHERE did=e.did AND event={:prev} AND created>={:since})
     AND e.did IN (SELECT did FROM ` + table + ` WHERE event={:prev} AND created>={:since})`).
				Bind(dbx.Params{"ev": step, "prev": prev, "since": since}).Row(&n)
		}
		if err != nil {
			return e.InternalServerError("Could not compute the funnel.", nil)
		}
		counts = append(counts, n)
		prev = step
	}
	type step struct {
		Event     string  `json:"event"`
		Visitors  int     `json:"visitors"`
		FromFirst float64 `json:"fromFirstPct"`
		FromPrev  float64 `json:"fromPrevPct"`
	}
	out := []step{}
	for i, s := range in.Steps {
		row := step{Event: s, Visitors: counts[i]}
		if counts[0] > 0 {
			row.FromFirst = float64(counts[i]) * 100 / float64(counts[0])
		}
		if i > 0 && counts[i-1] > 0 {
			row.FromPrev = float64(counts[i]) * 100 / float64(counts[i-1])
		} else if i > 0 {
			row.FromPrev = 0
		} else {
			row.FromPrev = 100
		}
		out = append(out, row)
	}
	return e.JSON(200, map[string]any{"steps": out, "days": in.Days})
}

// CohortRow is one weekly signup cohort's returning-visitor share.
type CohortRow struct {
	Week    string `json:"week"`
	New     int    `json:"new"`
	WeekNum []int  `json:"returning"`
}

// retentionHTTP buckets visitors by the week of their first event and shows
// how many came back in each following week.
func retentionHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	weeks := 8
	if v := e.Request.URL.Query().Get("weeks"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 2 || n > 12 {
			return e.BadRequestError("weeks must be 2-12.", nil)
		}
		weeks = n
	}
	now := time.Now().UTC()
	// week starts on Monday
	weekday := (int(now.Weekday()) + 6) % 7
	thisWeek := time.Date(now.Year(), now.Month(), now.Day()-weekday, 0, 0, 0, 0, time.UTC)
	rows := []CohortRow{}
	for w := weeks - 1; w >= 0; w-- {
		start := thisWeek.AddDate(0, 0, -7*w)
		end := start.AddDate(0, 0, 7)
		p := dbx.Params{"start": start.UnixMilli(), "end": end.UnixMilli()}
		var cohort int
		err := e.App.DB().NewQuery(`SELECT count(*) FROM (SELECT did, MIN(created) AS first FROM ` + table + `
   GROUP BY did HAVING first>={:start} AND first<{:end})`).Bind(p).Row(&cohort)
		if err != nil {
			return e.InternalServerError("Could not compute retention.", nil)
		}
		row := CohortRow{Week: start.Format("2006-01-02"), New: cohort, WeekNum: []int{}}
		for k := 0; k <= w; k++ {
			ws := start.AddDate(0, 0, 7*k)
			we := ws.AddDate(0, 0, 7)
			var back int
			err := e.App.DB().NewQuery(`SELECT count(DISTINCT did) FROM ` + table + `
    WHERE created>={:ws} AND created<{:we} AND did IN
     (SELECT did FROM ` + table + ` GROUP BY did HAVING MIN(created)>={:start} AND MIN(created)<{:end})`).
				Bind(dbx.Params{"ws": ws.UnixMilli(), "we": we.UnixMilli(), "start": p["start"], "end": p["end"]}).Row(&back)
			if err != nil {
				return e.InternalServerError("Could not compute retention.", nil)
			}
			row.WeekNum = append(row.WeekNum, back)
		}
		rows = append(rows, row)
	}
	return e.JSON(200, map[string]any{"cohorts": rows, "weeks": weeks})
}
