// Package requesttrace keeps bounded, redacted request and background spans in local SQLite.
package requesttrace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/router"
)

const Header = "X-NovaBase-Trace-Id"
const traceRoute = "/api/novabase/request-traces"
const maxSpans = 20000

var hexID = regexp.MustCompile(`^[a-f0-9]{32}$`)
var routeShape = regexp.MustCompile(`^[A-Za-z0-9_/.{}$-]{1,180}$`)
var registries sync.Map

type Token struct {
	Trace string `json:"trace"`
	Span  string `json:"span"`
}
type traceKey struct{}
type associated struct {
	token Token
	store *recorder
}
type span struct {
	ID       string `db:"id" json:"id"`
	Trace    string `db:"trace" json:"traceId"`
	Parent   string `db:"parent" json:"parentId,omitempty"`
	Kind     string `db:"kind" json:"kind"`
	Name     string `db:"name" json:"name"`
	Start    int64  `db:"started" json:"startedMs"`
	Duration int64  `db:"duration" json:"durationUs"`
	Status   int    `db:"status" json:"status"`
	Attempt  int    `db:"attempt" json:"attempt,omitempty"`
}
type recorder struct {
	app         core.App
	probability uint64
	jobs        chan span
	stop        chan struct{}
	done        chan struct{}
	stopOnce    sync.Once
	running     atomic.Bool
	drops       atomic.Uint64
}

func tokenID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}
func TokenFrom(ctx context.Context) Token {
	if ctx == nil {
		return Token{}
	}
	a, _ := ctx.Value(traceKey{}).(associated)
	return a.token
}
func Attach(ctx context.Context, app core.App, t Token) context.Context {
	if !hexID.MatchString(t.Trace) || !hexID.MatchString(t.Span) {
		return ctx
	}
	v, ok := registries.Load(app)
	if !ok {
		return ctx
	}
	return context.WithValue(ctx, traceKey{}, associated{t, v.(*recorder)})
}
func Start(ctx context.Context, kind string, attempt int) (context.Context, func(int)) {
	if ctx == nil {
		return context.Background(), func(int) {}
	}
	a, _ := ctx.Value(traceKey{}).(associated)
	if a.store == nil {
		return ctx, func(int) {}
	}
	switch kind {
	case "function", "queue", "record-webhook", "queue-webhook":
	default:
		return ctx, func(int) {}
	}
	id := tokenID()
	if id == "" {
		return ctx, func(int) {}
	}
	started := time.Now()
	record := span{ID: id, Trace: a.token.Trace, Parent: a.token.Span, Kind: kind, Name: kind, Start: started.UnixMilli(), Attempt: attempt}
	var once sync.Once
	return context.WithValue(ctx, traceKey{}, associated{Token{record.Trace, id}, a.store}), func(status int) {
		once.Do(func() {
			record.Status = status
			record.Duration = time.Since(started).Microseconds()
			a.store.record(record)
		})
	}
}
func (r *recorder) record(s span) {
	select {
	case r.jobs <- s:
	default:
		r.drops.Add(1)
	}
}
func (r *recorder) save(batch []span) error {
	return r.app.AuxRunInTransaction(func(tx core.App) error {
		for _, s := range batch {
			_, err := tx.AuxDB().NewQuery(`INSERT INTO _nb_request_spans(id,trace,parent,kind,name,started,duration,status,attempt) VALUES({:id},{:trace},{:parent},{:kind},{:name},{:start},{:dur},{:status},{:attempt})`).Bind(dbx.Params{"id": s.ID, "trace": s.Trace, "parent": s.Parent, "kind": s.Kind, "name": s.Name, "start": s.Start, "dur": s.Duration, "status": s.Status, "attempt": s.Attempt}).Execute()
			if err != nil {
				return err
			}
		}
		_, err := tx.AuxDB().NewQuery(`DELETE FROM _nb_request_spans WHERE seq <= (SELECT MAX(seq)-{:cap} FROM _nb_request_spans) OR started < {:old}`).Bind(dbx.Params{"old": time.Now().Add(-7 * 24 * time.Hour).UnixMilli(), "cap": maxSpans}).Execute()
		return err
	})
}
func (r *recorder) flush() {
	batch := []span{}
	for len(batch) < 128 {
		select {
		case s := <-r.jobs:
			batch = append(batch, s)
		default:
			if len(batch) > 0 {
				if r.save(batch) != nil {
					r.drops.Add(uint64(len(batch)))
				}
			}
			return
		}
	}
	if r.save(batch) != nil {
		r.drops.Add(uint64(len(batch)))
	}
}
func (r *recorder) middleware(e *core.RequestEvent) (err error) {
	if strings.HasPrefix(e.Request.URL.Path, traceRoute) || !strings.HasPrefix(e.Request.URL.Path, "/api/") || e.Request.URL.Path == "/api/realtime" {
		return e.Next()
	}
	id := tokenID()
	if id == "" {
		return e.Next()
	}
	n, _ := strconv.ParseUint(id[:8], 16, 32)
	if n >= r.probability {
		return e.Next()
	}
	token := Token{id, tokenID()}
	if token.Span == "" {
		return e.Next()
	}
	started := time.Now()
	e.Request = e.Request.WithContext(context.WithValue(e.Request.Context(), traceKey{}, associated{token, r}))
	e.Response.Header().Set(Header, id)
	defer func() {
		status := e.Status()
		if status == 0 {
			status = http.StatusOK
			if err != nil {
				status = router.ToApiError(err).Status
			}
		}
		method, pattern, ok := strings.Cut(e.Request.Pattern, " ")
		if !ok {
			method = e.Request.Method
			pattern = e.Request.Pattern
		}
		switch method {
		case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
		default:
			method = "HTTP"
		}
		if !routeShape.MatchString(pattern) {
			pattern = "unclassified"
		}
		name := method + " " + pattern
		r.record(span{ID: token.Span, Trace: id, Kind: "request", Name: name, Start: started.UnixMilli(), Duration: time.Since(started).Microseconds(), Status: status})
	}()
	return e.Next()
}

// Register enables tracing at the specified integer sampling percentage (0 disables collection).
func Register(app core.App, rate int) error {
	if rate < 0 || rate > 100 {
		return fmt.Errorf("NOVABASE_TRACE_PERCENT must be 0-100")
	}
	r := &recorder{app: app, probability: (uint64(1) << 32) * uint64(rate) / 100, jobs: make(chan span, 1024), stop: make(chan struct{}), done: make(chan struct{})}
	if rate > 0 {
		registries.Store(app, r)
	}
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil || rate == 0 {
			return err
		}
		_, err := app.AuxDB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_request_spans (seq INTEGER PRIMARY KEY AUTOINCREMENT,id TEXT UNIQUE NOT NULL,trace TEXT NOT NULL,parent TEXT NOT NULL,kind TEXT NOT NULL,name TEXT NOT NULL,started INTEGER NOT NULL,duration INTEGER NOT NULL,status INTEGER NOT NULL,attempt INTEGER NOT NULL);
  CREATE INDEX IF NOT EXISTS idx_nb_request_spans_trace ON _nb_request_spans(trace,started,seq);
  CREATE INDEX IF NOT EXISTS idx_nb_request_spans_time ON _nb_request_spans(started);
  CREATE INDEX IF NOT EXISTS idx_nb_request_spans_recent ON _nb_request_spans(kind,seq DESC);`).Execute()
		return err
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET(traceRoute, r.list).Bind(apis.RequireSuperuserAuth())
		e.Router.GET(traceRoute+"/{id}", r.detail).Bind(apis.RequireSuperuserAuth())
		if rate > 0 {
			e.Router.Bind(&hook.Handler[*core.RequestEvent]{Id: "novabaseRequestTrace", Priority: apis.DefaultActivityLoggerMiddlewarePriority - 1, Func: r.middleware})
			if r.running.CompareAndSwap(false, true) {
				go func() {
					defer close(r.done)
					ticker := time.NewTicker(100 * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-ticker.C:
							r.flush()
						case <-r.stop:
							for i := 0; i < 8 && len(r.jobs) > 0; i++ {
								r.flush()
							}
							return
						}
					}
				}()
			}
		}
		return e.Next()
	})
	if rate > 0 {
		app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error {
			registries.Delete(app)
			if r.running.Load() {
				r.stopOnce.Do(func() { close(r.stop) })
				select {
				case <-r.done:
				case <-time.After(2 * time.Second):
				}
			}
			return e.Next()
		})
		app.Cron().MustAdd("__nbRequestTraceExpiry__", "9 * * * *", func() { _ = r.save(nil) })
	}
	return nil
}

const columns = "id,trace,parent,kind,name,started,duration,status,attempt"

func (r *recorder) list(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	rows := []span{}
	code, err := strconv.Atoi(e.Request.URL.Query().Get("minStatus"))
	if err != nil || code < 100 || code > 599 {
		code = 100
	}
	if r.probability > 0 {
		if err := r.app.AuxDB().NewQuery("SELECT " + columns + " FROM _nb_request_spans WHERE kind='request' AND status >= {:status} ORDER BY seq DESC LIMIT 100").Bind(dbx.Params{"status": code}).All(&rows); err != nil {
			return e.InternalServerError("Could not read local traces.", nil)
		}
	}
	return e.JSON(200, map[string]any{"enabled": r.probability > 0, "dropped": r.drops.Load(), "requests": rows})
}
func (r *recorder) detail(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	id := e.Request.PathValue("id")
	rows := []span{}
	if !hexID.MatchString(id) || r.probability == 0 {
		return e.NotFoundError("Trace unavailable.", nil)
	}
	if err := r.app.AuxDB().NewQuery("SELECT " + columns + " FROM _nb_request_spans WHERE trace={:id} ORDER BY started,seq LIMIT 501").Bind(dbx.Params{"id": id}).All(&rows); err != nil {
		return e.InternalServerError("Could not read local trace.", nil)
	}
	if len(rows) == 0 {
		return e.NotFoundError("Trace unavailable.", nil)
	}
	return e.JSON(200, map[string]any{"traceId": id, "truncated": len(rows) > 500, "spans": rows[:min(500, len(rows))]})
}
