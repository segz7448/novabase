// Package crash collects client crash and error reports from apps, groups
// them by a stack fingerprint, and tracks occurrence counts and resolution
// state. The report endpoint is public (crashes happen for logged-out users
// too) and rate limited per IP; a valid app user token, when present, is
// recorded as the reporter. All data stays in the primary SQLite database.
package crash

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
)

// Base is the URL prefix of every crash reporting route.
const Base = "/api/novabase/crash"

const (
	groupsTable = "_nb_crash_groups"
	eventsTable = "_nb_crash_events"
)

// Group states.
const (
	Open     = "open"
	Resolved = "resolved"
)

// keepEvents is the per-group event retention cap; resolvedSweepDays is how
// long a resolved group is kept after its last occurrence.
const (
	keepEvents        = 50
	resolvedSweepDays = 30
	reportRate        = 30 // reports per IP per minute
	maxTotalEvents    = 20000
)

var (
	idShape   = regexp.MustCompile(`^[a-f0-9]{16}$`)
	kindShape = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,31}$`)
	errInput  = errors.New("invalid crash report")

	numbers = regexp.MustCompile(`\b\d+\b`)
	hexIDs  = regexp.MustCompile(`\b[0-9a-fA-F]{8,}\b`)
	quoted  = regexp.MustCompile(`"[^"]*"|'[^']*'`)
)

// Group is one deduplicated crash signature.
type Group struct {
	ID        string `db:"id" json:"id"`
	Message   string `db:"message" json:"message"`
	Kind      string `db:"kind" json:"kind"`
	App       string `db:"app" json:"app"`
	Stack     string `db:"stack" json:"stack"`
	Count     int64  `db:"count" json:"count"`
	FirstSeen int64  `db:"first_seen" json:"firstSeenMs"`
	LastSeen  int64  `db:"last_seen" json:"lastSeenMs"`
	Status    string `db:"status" json:"status"`
}

// Event is one individual report inside a group.
type Event struct {
	Seq      int64           `db:"seq" json:"-"`
	ID       string          `db:"id" json:"id"`
	Group    string          `db:"grp" json:"group"`
	Message  string          `db:"message" json:"message"`
	Stack    string          `db:"stack" json:"stack"`
	Kind     string          `db:"kind" json:"kind"`
	App      string          `db:"app" json:"app"`
	Version  string          `db:"version" json:"version"`
	Platform string          `db:"platform" json:"platform"`
	URL      string          `db:"url" json:"url"`
	Reporter string          `db:"reporter" json:"reporter"`
	Raw      string          `db:"data" json:"-"`
	Data     json.RawMessage `db:"-" json:"data"`
	Created  int64           `db:"created" json:"createdMs"`
}

const groupColumns = "id,message,kind,app,stack,count,first_seen,last_seen,status"
const eventColumns = "seq,id,grp,message,stack,kind,app,version,platform,url,reporter,data,created"

// Register binds the tables, routes, retention sweep and rate limiter.
func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_crash_groups (
   id TEXT PRIMARY KEY,message TEXT NOT NULL,kind TEXT NOT NULL,app TEXT NOT NULL DEFAULT '',
   stack TEXT NOT NULL DEFAULT '',count INTEGER NOT NULL DEFAULT 0,
   first_seen INTEGER NOT NULL,last_seen INTEGER NOT NULL,status TEXT NOT NULL DEFAULT 'open');
   CREATE INDEX IF NOT EXISTS idx_nb_crash_groups_seen ON _nb_crash_groups(status,last_seen DESC);
   CREATE TABLE IF NOT EXISTS _nb_crash_events (
   seq INTEGER PRIMARY KEY AUTOINCREMENT,id TEXT UNIQUE NOT NULL,grp TEXT NOT NULL,
   message TEXT NOT NULL,stack TEXT NOT NULL,kind TEXT NOT NULL,app TEXT NOT NULL DEFAULT '',
   version TEXT NOT NULL DEFAULT '',platform TEXT NOT NULL DEFAULT '',url TEXT NOT NULL DEFAULT '',
   reporter TEXT NOT NULL DEFAULT '',ip TEXT NOT NULL DEFAULT '',data TEXT NOT NULL DEFAULT '{}',
   created INTEGER NOT NULL);
   CREATE INDEX IF NOT EXISTS idx_nb_crash_events_grp ON _nb_crash_events(grp,seq DESC);
   CREATE TABLE IF NOT EXISTS _nb_crash_release_minutes (
     minute INTEGER NOT NULL, app TEXT NOT NULL, version TEXT NOT NULL,
     reports INTEGER NOT NULL, regressions INTEGER NOT NULL, PRIMARY KEY(app,version,minute));
   CREATE INDEX IF NOT EXISTS idx_nb_crash_release_minutes_time ON _nb_crash_release_minutes(minute);`).Execute()
		return err
	})
	limiter := &ipLimiter{hits: map[string][]int64{}}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST(Base+"/report", reportHTTP(limiter)).Bind(apis.BodyLimit(40 << 10))
		e.Router.GET(Base+"/groups", listGroups).Bind(apis.RequireSuperuserAuth())
		e.Router.GET(Base+"/groups/{id}", getGroup).Bind(apis.RequireSuperuserAuth())
		e.Router.PATCH(Base+"/groups/{id}", setGroup).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		e.Router.DELETE(Base+"/groups/{id}", deleteGroup).Bind(apis.RequireSuperuserAuth())
		e.Router.GET(Base+"/groups/{id}/events", listEvents).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})
	app.Store().Set("crash.quiet.sweep", core.QuietDataCron(app, false, "novabase-crash-sweep", "23 * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_crash_release_minutes UNION ALL SELECT 1 FROM _nb_crash_groups WHERE status='resolved')`, func() { sweep(app) }))
}

// sweep removes resolved groups idle for resolvedSweepDays and caps the
// total event volume.
func sweep(app core.App) {
	cut := time.Now().AddDate(0, 0, -resolvedSweepDays).UnixMilli()
	_, _ = app.DB().NewQuery(`DELETE FROM _nb_crash_release_minutes WHERE minute < {:cut}`).Bind(dbx.Params{"cut": time.Now().Add(-48*time.Hour).Unix() / 60}).Execute()
	_, _ = app.DB().NewQuery("DELETE FROM " + eventsTable + " WHERE grp IN (SELECT id FROM " + groupsTable + " WHERE status='" + Resolved + "' AND last_seen<{:cut})").Bind(dbx.Params{"cut": cut}).Execute()
	_, _ = app.DB().NewQuery("DELETE FROM " + groupsTable + " WHERE status='" + Resolved + "' AND last_seen<{:cut}").Bind(dbx.Params{"cut": cut}).Execute()
	_, _ = app.DB().NewQuery(`DELETE FROM ` + eventsTable + ` WHERE seq < (SELECT COALESCE(MIN(seq),0) FROM (SELECT seq FROM ` + eventsTable + ` ORDER BY seq DESC LIMIT {:keep}))`).Bind(dbx.Params{"keep": maxTotalEvents}).Execute()
}

// ---- fingerprint ---------------------------------------------------------

// normalizeMessage strips volatile values so one bug groups together.
func normalizeMessage(s string) string {
	s = quoted.ReplaceAllString(s, `"?"`)
	s = hexIDs.ReplaceAllString(s, "?")
	s = numbers.ReplaceAllString(s, "?")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// frames extracts the first meaningful stack lines (function and location).
func frames(stack string) []string {
	out := []string{}
	for _, line := range strings.Split(stack, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// skip crash reporter internals
		if strings.Contains(line, "novabase/crash.mjs") {
			continue
		}
		line = numbers.ReplaceAllString(line, "?")
		out = append(out, line)
		if len(out) == 3 {
			break
		}
	}
	return out
}

// fingerprint hashes the normalized message plus top frames. Frames alone
// would group different bugs sharing a call site; the message keeps them apart.
func fingerprint(message, stack string) string {
	parts := append([]string{normalizeMessage(message)}, frames(stack)...)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:8])
}

// ---- rate limiting -------------------------------------------------------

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
	if len(keep) >= reportRate {
		l.hits[ip] = keep
		return false
	}
	l.hits[ip] = append(keep, now)
	// bound the map: drop idle entries lazily
	if len(l.hits) > 10000 {
		for k, v := range l.hits {
			if len(v) == 0 {
				delete(l.hits, k)
			}
		}
	}
	return true
}

// ---- reporting -----------------------------------------------------------

type reportInput struct {
	Message  string          `json:"message"`
	Stack    string          `json:"stack"`
	Kind     string          `json:"kind"`
	App      string          `json:"app"`
	Version  string          `json:"version"`
	Platform string          `json:"platform"`
	URL      string          `json:"url"`
	Data     json.RawMessage `json:"data"`
}

func (in *reportInput) validate() error {
	in.Message = strings.TrimSpace(in.Message)
	if in.Message == "" || len(in.Message) > 500 || len(in.Stack) > 8000 || len(in.App) > 80 ||
		len(in.Version) > 40 || len(in.Platform) > 120 || len(in.URL) > 300 || len(in.Data) > 4096 {
		return errInput
	}
	if in.Kind == "" {
		in.Kind = "error"
	}
	if !kindShape.MatchString(in.Kind) {
		return errInput
	}
	if len(in.Data) > 0 {
		var object map[string]json.RawMessage
		if json.Unmarshal(in.Data, &object) != nil || object == nil {
			return errInput
		}
	} else {
		in.Data = json.RawMessage(`{}`)
	}
	return nil
}

func reportHTTP(limiter *ipLimiter) func(e *core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		e.Response.Header().Set("Cache-Control", "no-store")
		if !limiter.allow(e.RealIP()) {
			return router.NewApiError(http.StatusTooManyRequests, "Too many reports from this address.", nil)
		}
		var in reportInput
		if err := e.BindBody(&in); err != nil || in.validate() != nil {
			return e.BadRequestError("Invalid crash report.", nil)
		}
		reporter := ""
		if e.Auth != nil && !e.Auth.IsSuperuser() && e.Auth.Collection().IsAuth() {
			reporter = e.Auth.Id
		}
		id, groupID, err := Report(e.App, in, reporter, e.RealIP())
		if err != nil {
			return e.InternalServerError("Could not store the report.", nil)
		}
		wakeSweep(e.App)
		return e.JSON(http.StatusCreated, map[string]any{"id": id, "group": groupID})
	}
}

// Report stores one crash report, creating or updating its group. A resolved
// group that reoccurs reopens.
func Report(app core.App, in reportInput, reporter, ip string) (id, groupID string, err error) {
	if in.validate() != nil {
		return "", "", errInput
	}
	groupID = fingerprint(in.Message, in.Stack)
	var stamp [16]byte
	if _, err = rand.Read(stamp[:]); err != nil {
		return "", "", err
	}
	id = hex.EncodeToString(stamp[:])
	now := time.Now().UnixMilli()
	err = app.RunInTransaction(func(tx core.App) error {
		p := dbx.Params{
			"grp": groupID, "id": id, "message": in.Message, "stack": in.Stack, "kind": in.Kind,
			"app": in.App, "version": in.Version, "platform": in.Platform, "url": in.URL,
			"reporter": reporter, "ip": ip, "data": string(in.Data), "now": now,
		}
		if in.App != "" && in.Version != "" {
			p["minute"] = now / 60000
			_, err := tx.DB().NewQuery(`INSERT INTO _nb_crash_release_minutes(minute,app,version,reports,regressions)
    VALUES({:minute},{:app},{:version},1,CASE WHEN EXISTS(SELECT 1 FROM _nb_crash_groups WHERE id={:grp} AND status='resolved' AND (app={:app} OR EXISTS(SELECT 1 FROM _nb_crash_events WHERE grp={:grp} AND app={:app}))) THEN 1 ELSE 0 END)
    ON CONFLICT(app,version,minute) DO UPDATE SET reports=reports+1,regressions=regressions+excluded.regressions`).Bind(p).Execute()
			if err != nil {
				return err
			}
		}
		_, err := tx.DB().NewQuery(`INSERT INTO ` + groupsTable + `(id,message,kind,app,stack,count,first_seen,last_seen,status)
   VALUES({:grp},{:message},{:kind},{:app},{:stack},1,{:now},{:now},'` + Open + `')
   ON CONFLICT(id) DO UPDATE SET count=count+1,last_seen={:now},status='` + Open + `',
    message=CASE WHEN {:message}!='' THEN {:message} ELSE message END,
    app=CASE WHEN {:app}!='' THEN {:app} ELSE app END`).Bind(p).Execute()
		if err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery(`INSERT INTO ` + eventsTable + `(id,grp,message,stack,kind,app,version,platform,url,reporter,ip,data,created)
   VALUES({:id},{:grp},{:message},{:stack},{:kind},{:app},{:version},{:platform},{:url},{:reporter},{:ip},{:data},{:now})`).Bind(p).Execute(); err != nil {
			return err
		}
		// per-group retention: keep the newest keepEvents events
		_, err = tx.DB().NewQuery(`DELETE FROM ` + eventsTable + ` WHERE grp={:grp} AND seq <
   (SELECT COALESCE(MIN(seq),0) FROM (SELECT seq FROM ` + eventsTable + ` WHERE grp={:grp} ORDER BY seq DESC LIMIT {:keep}))`).Bind(dbx.Params{"grp": groupID, "keep": keepEvents}).Execute()
		return err
	})
	return id, groupID, err
}

// ---- admin API -----------------------------------------------------------

func listGroups(e *core.RequestEvent) error {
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
	criteria := ""
	p := dbx.Params{"limit": limit + 1}
	if s := q.Get("status"); s != "" {
		if s != Open && s != Resolved {
			return e.BadRequestError("Unknown status filter.", nil)
		}
		criteria += " AND status={:status}"
		p["status"] = s
	}
	if cursor := q.Get("cursor"); cursor != "" {
		n, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil {
			return e.BadRequestError("Invalid groups cursor.", nil)
		}
		criteria += " AND last_seen<{:cursor}"
		p["cursor"] = n
	}
	rows := []Group{}
	err := e.App.DB().NewQuery("SELECT " + groupColumns + " FROM " + groupsTable + " WHERE 1=1" + criteria + " ORDER BY last_seen DESC LIMIT {:limit}").Bind(p).All(&rows)
	if err != nil {
		return e.InternalServerError("Could not list groups.", nil)
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = strconv.FormatInt(rows[len(rows)-1].LastSeen, 10)
	}
	return e.JSON(200, map[string]any{"items": rows, "nextCursor": next})
}

func findGroup(e *core.RequestEvent) (*Group, error) {
	id := e.Request.PathValue("id")
	if !idShape.MatchString(id) {
		return nil, e.NotFoundError("Group not found.", nil)
	}
	var g Group
	if err := e.App.DB().NewQuery("SELECT " + groupColumns + " FROM " + groupsTable + " WHERE id={:id}").Bind(dbx.Params{"id": id}).One(&g); err != nil {
		return nil, e.NotFoundError("Group not found.", nil)
	}
	return &g, nil
}

func getGroup(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	g, err := findGroup(e)
	if err != nil {
		return err
	}
	rows := []Event{}
	if err := e.App.DB().NewQuery("SELECT " + eventColumns + " FROM " + eventsTable + " WHERE grp={:id} ORDER BY seq DESC LIMIT 20").Bind(dbx.Params{"id": g.ID}).All(&rows); err != nil {
		return e.InternalServerError("Could not read events: "+err.Error(), nil)
	}
	return e.JSON(200, map[string]any{"group": g, "events": rows})
}

func setGroup(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	g, err := findGroup(e)
	if err != nil {
		return err
	}
	var in struct {
		Status string `json:"status"`
	}
	if e.BindBody(&in) != nil || (in.Status != Open && in.Status != Resolved) {
		return e.BadRequestError("Supply status open or resolved.", nil)
	}
	if _, err := e.App.DB().NewQuery("UPDATE " + groupsTable + " SET status={:status} WHERE id={:id}").Bind(dbx.Params{"status": in.Status, "id": g.ID}).Execute(); err != nil {
		return e.InternalServerError("Could not update the group.", nil)
	}
	wakeSweep(e.App)
	return e.JSON(200, map[string]any{"id": g.ID, "status": in.Status})
}

func deleteGroup(e *core.RequestEvent) error {
	g, err := findGroup(e)
	if err != nil {
		return err
	}
	p := dbx.Params{"id": g.ID}
	if _, err := e.App.DB().NewQuery("DELETE FROM " + eventsTable + " WHERE grp={:id}").Bind(p).Execute(); err != nil {
		return e.InternalServerError("Could not delete the group.", nil)
	}
	if _, err := e.App.DB().NewQuery("DELETE FROM " + groupsTable + " WHERE id={:id}").Bind(p).Execute(); err != nil {
		return e.InternalServerError("Could not delete the group.", nil)
	}
	return e.NoContent(http.StatusNoContent)
}

func listEvents(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	g, err := findGroup(e)
	if err != nil {
		return err
	}
	q := e.Request.URL.Query()
	limit := 20
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 100 {
			limit = n
		} else {
			return e.BadRequestError("limit must be 1-100.", nil)
		}
	}
	p := dbx.Params{"id": g.ID, "limit": limit + 1}
	criteria := ""
	if cursor := q.Get("cursor"); cursor != "" {
		n, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil {
			return e.BadRequestError("Invalid events cursor.", nil)
		}
		criteria += " AND seq<{:cursor}"
		p["cursor"] = n
	}
	rows := []Event{}
	if err := e.App.DB().NewQuery("SELECT " + eventColumns + " FROM " + eventsTable + " WHERE grp={:id}" + criteria + " ORDER BY seq DESC LIMIT {:limit}").Bind(p).All(&rows); err != nil {
		return e.InternalServerError("Could not read events: "+err.Error(), nil)
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = strconv.FormatInt(rows[len(rows)-1].Seq, 10)
	}
	return e.JSON(200, map[string]any{"items": rows, "nextCursor": next})
}

func wakeSweep(app core.App) {
	if wake, ok := app.Store().Get("crash.quiet.sweep").(func()); ok {
		wake()
	}
}
