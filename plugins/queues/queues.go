// Package queues adds durable job queues stored in SQLite.
//
// Jobs live in the _nb_jobs collection and survive restarts. A queue is
// configured by a record in _nb_queues:
//
//	name          queue name
//	handler_type  function | webhook | pull
//	target        NovaFunction name, or webhook URL (unused for pull)
//	concurrency   parallel workers (default 1)
//	max_attempts  tries before the job is dead-lettered (default 5)
//	backoff       base retry delay in seconds, doubled each try, max 1h (default 10)
//	timeout       seconds a worker may hold a job (default 30)
//
// "function" queues run the NovaFunction with the payload as ctx.body.
// "webhook" queues POST the payload as JSON. "pull" queues are drained by an
// external worker with the dequeue, ack and nack endpoints. A queue with no
// config record behaves like a pull queue.
//
// All endpoints are superuser only:
//
//	POST /api/novabase/queues/{queue}/enqueue   {payload, delay, priority, max_attempts, dedupe_key}
//	POST /api/novabase/queues/{queue}/dequeue   {n, timeout}
//	POST /api/novabase/jobs/{id}/ack            {result}
//	POST /api/novabase/jobs/{id}/nack           {error}
//	POST /api/novabase/jobs/{id}/retry          move a dead or done job back to pending
//	GET  /api/novabase/queues                   counts per queue and status
//
// A job whose worker dies is picked up again after its lock expires.
// Failed jobs retry with exponential backoff, then become "dead".
package queues

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/functions"
	"github.com/segz7448/novabase/plugins/requesttrace"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/types"
)

const (
	JobsCollection   = "_nb_jobs"
	QueuesCollection = "_nb_queues"
)

var nameRe = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)

type plugin struct {
	app          core.App
	mu           sync.Mutex
	running      map[string]int // queue -> in-flight jobs
	internal     map[string]InternalQueue
	wakeCleanup  func()
	quietServing atomic.Bool
	workers      sync.WaitGroup
}

// Options for Enqueue.
type Options struct {
	Delay       time.Duration
	Priority    float64
	MaxAttempts int
	DedupeKey   string
	Trace       requesttrace.Token
}

var instances sync.Map

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App) {
	if err := Register(app); err != nil {
		panic(err)
	}
}

// Register registers the queues plugin.
func Register(app core.App) error {
	p := &plugin{app: app, running: map[string]int{}, internal: map[string]InternalQueue{}}
	instances.Store(app, p)

	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return p.ensureCollections()
	})

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		su := apis.RequireSuperuserAuth()
		e.Router.POST("/api/novabase/queues/{queue}/enqueue", p.enqueueHTTP).Bind(su)
		e.Router.POST("/api/novabase/queues/{queue}/dequeue", p.dequeueHTTP).Bind(su)
		e.Router.POST("/api/novabase/jobs/{id}/ack", p.ackHTTP).Bind(su)
		e.Router.POST("/api/novabase/jobs/{id}/nack", p.nackHTTP).Bind(su)
		e.Router.POST("/api/novabase/jobs/{id}/retry", p.retryHTTP).Bind(su)
		e.Router.GET("/api/novabase/queues", p.stats).Bind(su)
		if core.Quiet(app) == nil {
			go p.loop()
		} else {
			p.quietServing.Store(true)
			p.quietWake()
		}
		return e.Next()
	})

	if core.Quiet(app) != nil {
		app.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{Priority: 950, Func: func(e *core.TerminateEvent) error {
			p.quietServing.Store(false)
			p.workers.Wait()
			return e.Next()
		}})
		onChange := func(e *core.RecordEvent) error {
			p.quietWake()
			if e.Record.Collection().Name == JobsCollection {
				p.wakeCleanup()
			}
			return e.Next()
		}
		for _, name := range []string{QueuesCollection, JobsCollection} {
			app.OnRecordAfterCreateSuccess(name).BindFunc(onChange)
			app.OnRecordAfterUpdateSuccess(name).BindFunc(onChange)
			app.OnRecordAfterDeleteSuccess(name).BindFunc(onChange)
		}
	}

	p.wakeCleanup = core.QuietDataCron(app, false, "__nbQueuesCleanup__", "17 * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_jobs WHERE status='done')`, func() {
		cut := types.NowDateTime().Add(-7 * 24 * time.Hour).String()
		app.DB().NewQuery("DELETE FROM " + JobsCollection + " WHERE status = 'done' AND updated < {:c}").Bind(dbx.Params{"c": cut}).Execute()
	})
	return nil
}

func (p *plugin) ensureCollections() error {
	if _, err := p.app.FindCollectionByNameOrId(QueuesCollection); err != nil {
		c := core.NewBaseCollection(QueuesCollection)
		c.System = true
		c.Fields.Add(
			&core.TextField{Name: "name", Required: true, Pattern: nameRe.String()},
			&core.SelectField{Name: "handler_type", Required: true, MaxSelect: 1, Values: []string{"function", "webhook", "pull"}},
			&core.TextField{Name: "target"},
			&core.NumberField{Name: "concurrency"},
			&core.NumberField{Name: "max_attempts"},
			&core.NumberField{Name: "backoff"},
			&core.NumberField{Name: "timeout"},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		c.AddIndex("idx_nb_queues_name", true, "name", "")
		if err := p.app.Save(c); err != nil {
			return err
		}
	}
	if _, err := p.app.FindCollectionByNameOrId(JobsCollection); err != nil {
		c := core.NewBaseCollection(JobsCollection)
		c.System = true
		c.Fields.Add(
			&core.TextField{Name: "queue", Required: true},
			&core.JSONField{Name: "payload", MaxSize: 5 << 20},
			&core.SelectField{Name: "status", Required: true, MaxSelect: 1, Values: []string{"pending", "running", "done", "dead"}},
			&core.NumberField{Name: "priority"},
			&core.NumberField{Name: "attempts"},
			&core.NumberField{Name: "max_attempts"},
			&core.DateField{Name: "run_at"},
			&core.DateField{Name: "locked_until"},
			&core.TextField{Name: "dedupe_key"},
			&core.TextField{Name: "trace_id", Hidden: true, Max: 32},
			&core.TextField{Name: "trace_parent", Hidden: true, Max: 32},
			&core.TextField{Name: "last_error"},
			&core.JSONField{Name: "result", MaxSize: 2 << 20},
			&core.AutodateField{Name: "created", OnCreate: true},
			&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
		)
		c.AddIndex("idx_nb_jobs_pick", false, "queue, status, run_at", "")
		if err := p.app.Save(c); err != nil {
			return err
		}
	} else {
		c, err := p.app.FindCollectionByNameOrId(JobsCollection)
		if err != nil {
			return err
		}
		if c.Fields.GetByName("trace_id") == nil || c.Fields.GetByName("trace_parent") == nil {
			for _, name := range []string{"trace_id", "trace_parent"} {
				if c.Fields.GetByName(name) == nil {
					c.Fields.Add(&core.TextField{Name: name, Hidden: true, Max: 32})
				}
			}
			if err := p.app.Save(c); err != nil {
				return err
			}
		}
	}
	return nil
}

// Enqueue adds a job from Go code and returns it.
func Enqueue(app core.App, queue string, payload any, o Options) (*core.Record, error) {
	v, ok := instances.Load(app)
	if !ok {
		return nil, errors.New("queues plugin is not registered")
	}
	return v.(*plugin).enqueue(queue, payload, o)
}

func (p *plugin) queueConf(name string) *core.Record {
	r, err := p.app.FindFirstRecordByData(QueuesCollection, "name", name)
	if err != nil {
		return nil
	}
	return r
}

func (p *plugin) enqueue(queue string, payload any, o Options) (*core.Record, error) {
	if strings.HasPrefix(queue, internalPrefix) {
		return nil, errors.New("reserved internal queue")
	}
	return enqueue(p.app, queue, payload, o, nil)
}

// EnqueueConfigured saves a job using a specific queue configuration and the
// caller's app transaction. Unlike Enqueue, it never falls back to an
// unconfigured pull queue. The configuration must be read with that app.
func EnqueueConfigured(app core.App, config *core.Record, payload any, o Options) (*core.Record, error) {
	if config == nil || config.Collection().Name != QueuesCollection || strings.HasPrefix(config.GetString("name"), internalPrefix) {
		return nil, errors.New("configured queue required")
	}
	return enqueue(app, config.GetString("name"), payload, o, config)
}

func enqueue(app core.App, queue string, payload any, o Options, config *core.Record) (*core.Record, error) {
	if !nameRe.MatchString(queue) {
		return nil, errors.New("invalid queue name")
	}
	if o.DedupeKey != "" {
		var id string
		err := app.DB().NewQuery("SELECT id FROM " + JobsCollection + " WHERE queue={:q} AND dedupe_key={:k} AND status IN ('pending','running') LIMIT 1").
			Bind(dbx.Params{"q": queue, "k": o.DedupeKey}).Row(&id)
		if err == nil && id != "" {
			return app.FindRecordById(JobsCollection, id)
		}
	}
	col, err := app.FindCollectionByNameOrId(JobsCollection)
	if err != nil {
		return nil, err
	}
	max := o.MaxAttempts
	if max <= 0 {
		max = 5
		if config == nil {
			config, _ = app.FindFirstRecordByData(QueuesCollection, "name", queue)
		}
		if config != nil && config.GetInt("max_attempts") > 0 {
			max = config.GetInt("max_attempts")
		}
	}
	r := core.NewRecord(col)
	r.Set("queue", queue)
	r.Set("payload", payload)
	r.Set("status", "pending")
	r.Set("priority", o.Priority)
	r.Set("attempts", 0)
	r.Set("max_attempts", max)
	r.Set("run_at", types.NowDateTime().Add(o.Delay))
	r.Set("dedupe_key", o.DedupeKey)
	r.Set("trace_id", o.Trace.Trace)
	r.Set("trace_parent", o.Trace.Span)
	if err := app.Save(r); err != nil {
		return nil, err
	}
	return r, nil
}

// claim atomically moves one due job of the queue to running.
func (p *plugin) claim(queue string, lock time.Duration) (*core.Record, error) {
	now := types.NowDateTime()
	var id string
	err := p.app.DB().NewQuery(`UPDATE ` + JobsCollection + ` SET status='running', attempts=attempts+1, locked_until={:lock}, updated={:now}
WHERE id = (SELECT id FROM ` + JobsCollection + ` WHERE queue={:q} AND ((status='pending' AND run_at<={:now}) OR (status='running' AND locked_until<={:now}))
ORDER BY priority DESC, run_at ASC LIMIT 1) RETURNING id`).
		Bind(dbx.Params{"q": queue, "now": now.String(), "lock": now.Add(lock).String()}).Row(&id)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && id == "") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return p.app.FindRecordById(JobsCollection, id)
}

func (p *plugin) finish(r *core.Record, result any, jobErr error) {
	if strings.HasPrefix(r.GetString("queue"), internalPrefix) {
		if err := p.finishInternal(r, result, jobErr); err != nil {
			p.app.Logger().Error("queues: save internal job", "id", r.Id, "error", err)
		}
		return
	}
	if jobErr == nil {
		r.Set("status", "done")
		r.Set("result", result)
		r.Set("last_error", "")
		r.Set("locked_until", "")
	} else {
		msg := jobErr.Error()
		if len(msg) > 1000 {
			msg = msg[:1000]
		}
		r.Set("last_error", msg)
		r.Set("locked_until", "")
		if r.GetInt("attempts") >= r.GetInt("max_attempts") {
			r.Set("status", "dead")
		} else {
			backoff := 10
			if strings.HasPrefix(r.GetString("queue"), internalPrefix) {
				backoff = 1
			} else if c := p.queueConf(r.GetString("queue")); c != nil && c.GetInt("backoff") > 0 {
				backoff = c.GetInt("backoff")
			}
			d := time.Duration(backoff) * time.Second << uint(r.GetInt("attempts")-1)
			if d > time.Hour || d <= 0 {
				d = time.Hour
			}
			r.Set("status", "pending")
			r.Set("run_at", types.NowDateTime().Add(d))
		}
	}
	if err := p.app.Save(r); err != nil {
		p.app.Logger().Error("queues: save job", "id", r.Id, "error", err.Error())
	}
}

func (p *plugin) loop() {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for range t.C {
		if p.app.IsBootstrapped() {
			_, _ = p.pump(false)
		}
	}
}

func (p *plugin) quietWake() {
	if q := core.Quiet(p.app); q != nil && p.quietServing.Load() {
		q.Scheduler.Request("queues.dispatch", time.Time{}, p.quietRun)
	}
}

func (p *plugin) quietRun() {
	if !p.app.IsBootstrapped() {
		return
	}
	next, err := p.pump(true)
	if err != nil {
		next = time.Now().Add(time.Second)
	}
	if !next.IsZero() {
		core.Quiet(p.app).Scheduler.Request("queues.dispatch", next, p.quietRun)
	}
}

func (p *plugin) due(name string) (time.Time, error) {
	var due sql.NullString
	err := p.app.DB().NewQuery(`SELECT MIN(CASE WHEN status='running' THEN locked_until ELSE run_at END)
  FROM _nb_jobs WHERE queue={:q} AND status IN ('pending','running')`).Bind(dbx.Params{"q": name}).Row(&due)
	if err != nil || !due.Valid {
		return time.Time{}, err
	}
	dt, err := types.ParseDateTime(due.String)
	if err != nil || dt.IsZero() {
		return time.Now(), nil
	}
	return dt.Time(), nil
}

func (p *plugin) pump(quiet bool) (time.Time, error) {
	var next time.Time
	eligible := func(name string) (bool, error) {
		if !quiet {
			return true, nil
		}
		due, err := p.due(name)
		if err != nil || due.IsZero() {
			return false, err
		}
		if due.After(time.Now()) {
			if next.IsZero() || due.Before(next) {
				next = due
			}
			return false, nil
		}
		return true, nil
	}
	for name, conf := range p.internal {
		if p.atCapacity(name, 1) {
			continue
		}
		due, err := eligible(name)
		if err != nil {
			return next, err
		}
		if due && !p.pumpInternalOne(name, conf) && quiet {
			return time.Now().Add(time.Second), nil
		}
	}
	confs, err := p.app.FindAllRecords(QueuesCollection)
	if err != nil {
		return next, err
	}
	for _, c := range confs {
		ht := c.GetString("handler_type")
		name := c.GetString("name")
		if ht == "pull" || ht == "" || strings.HasPrefix(name, internalPrefix) {
			continue
		}
		conc := max(c.GetInt("concurrency"), 1)
		timeout := time.Duration(c.GetInt("timeout")) * time.Second
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		for !p.atCapacity(name, conc) {
			due, err := eligible(name)
			if err != nil {
				return next, err
			}
			if !due {
				break
			}
			p.mu.Lock()
			p.running[name]++
			p.mu.Unlock()
			job, err := p.claim(name, timeout+5*time.Second)
			if err != nil || job == nil {
				p.mu.Lock()
				p.running[name]--
				p.mu.Unlock()
				if quiet && err != nil {
					return next, err
				}
				if quiet {
					return time.Now().Add(time.Second), nil
				}
				break
			}
			p.workers.Add(1)
			go func(job *core.Record, ht, target string) {
				defer p.workers.Done()
				defer p.workerDone(name)
				res, err := p.runHandler(job, ht, target, timeout)
				p.finish(job, res, err)
			}(job, ht, c.GetString("target"))
		}
	}
	return next, nil
}

func (p *plugin) atCapacity(name string, capacity int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running[name] >= capacity
}

func (p *plugin) workerDone(name string) {
	p.mu.Lock()
	p.running[name]--
	p.mu.Unlock()
	p.quietWake()
	if p.wakeCleanup != nil {
		p.wakeCleanup()
	}
}

func jobToken(job *core.Record) requesttrace.Token {
	return requesttrace.Token{Trace: job.GetString("trace_id"), Span: job.GetString("trace_parent")}
}

func (p *plugin) runHandler(job *core.Record, ht, target string, timeout time.Duration) (res any, err error) {
	ctx := requesttrace.Attach(context.Background(), p.app, jobToken(job))
	ctx, done := requesttrace.Start(ctx, "queue", job.GetInt("attempts"))
	defer func() {
		if err != nil {
			done(500)
		} else {
			done(200)
		}
	}()
	var payload any
	if raw := job.GetString("payload"); raw != "" {
		_ = json.Unmarshal([]byte(raw), &payload)
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("handler panic: %v", r)
		}
	}()
	switch ht {
	case "function":
		return functions.InvokeWithContext(ctx, p.app, target, payload)
	case "webhook":
		ctx, finish := requesttrace.Start(ctx, "queue-webhook", job.GetInt("attempts"))
		status := 0
		defer func() { finish(status) }()
		body, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, "POST", target, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-NovaBase-Job-Id", job.Id)
		req.Header.Set("X-NovaBase-Queue", job.GetString("queue"))
		req.Header.Set("X-NovaBase-Attempt", fmt.Sprint(job.GetInt("attempts")))
		resp, err := (&http.Client{Timeout: timeout}).Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		status = resp.StatusCode
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return nil, fmt.Errorf("webhook returned %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
		}
		var out any
		if json.Unmarshal(b, &out) != nil {
			out = string(b)
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown handler type %q", ht)
}

func jobJSON(r *core.Record) map[string]any {
	var payload, result any
	_ = json.Unmarshal([]byte(r.GetString("payload")), &payload)
	_ = json.Unmarshal([]byte(r.GetString("result")), &result)
	return map[string]any{
		"id": r.Id, "queue": r.GetString("queue"), "status": r.GetString("status"),
		"payload": payload, "result": result, "attempts": r.GetInt("attempts"), "max_attempts": r.GetInt("max_attempts"),
		"run_at": r.GetString("run_at"), "last_error": r.GetString("last_error"),
	}
}

func (p *plugin) enqueueHTTP(e *core.RequestEvent) error {
	var in struct {
		Payload     any     `json:"payload"`
		Delay       float64 `json:"delay"`
		Priority    float64 `json:"priority"`
		MaxAttempts int     `json:"max_attempts"`
		DedupeKey   string  `json:"dedupe_key"`
	}
	if err := e.BindBody(&in); err != nil {
		return e.BadRequestError("Invalid body.", err)
	}
	r, err := p.enqueue(e.Request.PathValue("queue"), in.Payload, Options{
		Delay: time.Duration(in.Delay * float64(time.Second)), Priority: in.Priority, MaxAttempts: in.MaxAttempts, DedupeKey: in.DedupeKey, Trace: requesttrace.TokenFrom(e.Request.Context()),
	})
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	return e.JSON(http.StatusOK, jobJSON(r))
}

func (p *plugin) dequeueHTTP(e *core.RequestEvent) error {
	if strings.HasPrefix(e.Request.PathValue("queue"), internalPrefix) {
		return e.BadRequestError("Reserved internal queue.", nil)
	}
	var in struct {
		N       int `json:"n"`
		Timeout int `json:"timeout"`
	}
	_ = e.BindBody(&in)
	if in.N <= 0 || in.N > 100 {
		in.N = 1
	}
	if in.Timeout <= 0 {
		in.Timeout = 30
	}
	out := []map[string]any{}
	for i := 0; i < in.N; i++ {
		j, err := p.claim(e.Request.PathValue("queue"), time.Duration(in.Timeout)*time.Second)
		if err != nil || j == nil {
			break
		}
		out = append(out, jobJSON(j))
	}
	return e.JSON(http.StatusOK, map[string]any{"jobs": out})
}

func (p *plugin) job(e *core.RequestEvent) (*core.Record, error) {
	r, err := p.app.FindRecordById(JobsCollection, e.Request.PathValue("id"))
	if err != nil {
		return nil, e.NotFoundError("Job not found.", nil)
	}
	return r, nil
}

func (p *plugin) ackHTTP(e *core.RequestEvent) error {
	r, err := p.job(e)
	if err != nil {
		return err
	}
	if strings.HasPrefix(r.GetString("queue"), internalPrefix) {
		return e.BadRequestError("Reserved internal queue.", nil)
	}
	if r.GetString("status") != "running" {
		return e.BadRequestError("Job is not running (its lock may have expired).", nil)
	}
	var in struct {
		Result any `json:"result"`
	}
	_ = e.BindBody(&in)
	p.finish(r, in.Result, nil)
	return e.JSON(http.StatusOK, jobJSON(r))
}

func (p *plugin) nackHTTP(e *core.RequestEvent) error {
	r, err := p.job(e)
	if err != nil {
		return err
	}
	if strings.HasPrefix(r.GetString("queue"), internalPrefix) {
		return e.BadRequestError("Reserved internal queue.", nil)
	}
	if r.GetString("status") != "running" {
		return e.BadRequestError("Job is not running (its lock may have expired).", nil)
	}
	var in struct {
		Error string `json:"error"`
	}
	_ = e.BindBody(&in)
	if in.Error == "" {
		in.Error = "nack"
	}
	p.finish(r, nil, errors.New(in.Error))
	return e.JSON(http.StatusOK, jobJSON(r))
}

func (p *plugin) retryHTTP(e *core.RequestEvent) error {
	r, err := p.job(e)
	if err != nil {
		return err
	}
	if s := r.GetString("status"); s != "dead" && s != "done" {
		return e.BadRequestError("Only dead or done jobs can be retried.", nil)
	}
	r.Set("status", "pending")
	r.Set("attempts", 0)
	r.Set("run_at", types.NowDateTime())
	r.Set("last_error", "")
	if err := p.app.Save(r); err != nil {
		return e.InternalServerError("", err)
	}
	return e.JSON(http.StatusOK, jobJSON(r))
}

func (p *plugin) stats(e *core.RequestEvent) error {
	type row struct {
		Queue  string `db:"queue" json:"queue"`
		Status string `db:"status" json:"status"`
		N      int    `db:"n" json:"n"`
	}
	var rows []row
	if err := p.app.DB().NewQuery("SELECT queue, status, COUNT(*) AS n FROM " + JobsCollection + " GROUP BY queue, status").All(&rows); err != nil {
		return e.InternalServerError("", err)
	}
	out := map[string]map[string]int{}
	for _, r := range rows {
		if out[r.Queue] == nil {
			out[r.Queue] = map[string]int{"pending": 0, "running": 0, "done": 0, "dead": 0}
		}
		out[r.Queue][r.Status] = r.N
	}
	return e.JSON(http.StatusOK, map[string]any{"queues": out})
}
