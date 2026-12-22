// Package workflows runs bounded, persisted administrator-defined workflows in SQLite.
package workflows

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/functions"
	"github.com/segz7448/novabase/plugins/queues"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/security"
)

const (
	maxSteps  = 32
	maxActive = 100
	maxOutput = 64 << 10
	lease     = 5 * time.Minute // exceeds the trusted embedded function runtime cap
)

var namePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var queuePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
var idPattern = regexp.MustCompile(`^[A-Za-z0-9]{24}$`)
var errCapacity = errors.New("workflow capacity reached")
var errChanged = errors.New("workflow state changed")

type step struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Target   string `json:"target,omitempty"`
	Seconds  int    `json:"seconds,omitempty"`
	Attempts int    `json:"attempts,omitempty"`
}
type definition struct {
	Name  string          `json:"name"`
	Steps []step          `json:"steps"`
	Input json.RawMessage `json:"input,omitempty"`
}

func (d *definition) validate() bool {
	if !namePattern.MatchString(d.Name) || len(d.Steps) == 0 || len(d.Steps) > maxSteps || len(d.Input) > maxOutput {
		return false
	}
	used := map[string]bool{}
	for i := range d.Steps {
		s := &d.Steps[i]
		if !namePattern.MatchString(s.Name) || used[s.Name] {
			return false
		}
		used[s.Name] = true
		switch s.Kind {
		case "function":
			if !namePattern.MatchString(s.Target) || s.Seconds != 0 || s.Attempts < 0 || s.Attempts > 8 {
				return false
			}
			if s.Attempts == 0 {
				s.Attempts = 3
			}
		case "queue":
			if !queuePattern.MatchString(s.Target) || strings.HasPrefix(s.Target, "__nb_internal.") || s.Seconds != 0 || s.Attempts != 0 {
				return false
			}
		case "wait":
			if s.Seconds < 1 || s.Seconds > 30*24*3600 || s.Target != "" || s.Attempts != 0 {
				return false
			}
		case "approval":
			if s.Seconds != 0 || s.Target != "" || s.Attempts != 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

type runRow struct {
	ID         string `db:"id" json:"id"`
	Name       string `db:"name" json:"name"`
	State      string `db:"state" json:"state"`
	Cursor     int    `db:"cursor" json:"cursor"`
	Steps      int    `db:"steps" json:"stepCount"`
	Attempt    int    `db:"attempt" json:"attempt"`
	Ready      int64  `db:"ready" json:"readyAt"`
	Updated    int64  `db:"updated" json:"updatedAt"`
	Created    int64  `db:"created" json:"createdAt"`
	Owner      string `db:"owner" json:"startedBy"`
	Job        string `db:"job" json:"queueJobId,omitempty"`
	Version    string `db:"version" json:"version"`
	Definition string `db:"definition" json:"-"`
}
type entry struct {
	At     int64  `db:"at" json:"at"`
	Cursor int    `db:"cursor" json:"cursor"`
	Kind   string `db:"kind" json:"kind"`
	Actor  string `db:"actor" json:"actor,omitempty"`
	Detail string `db:"detail" json:"detail,omitempty"`
}
type engine struct {
	app     core.App
	mu      sync.Mutex
	cancel  context.CancelFunc
	workers chan struct{}
	active  sync.WaitGroup
}

func Register(app core.App) {
	p := &engine{app: app, workers: make(chan struct{}, 2)}
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		for _, q := range []string{
			`CREATE TABLE IF NOT EXISTS _nb_workflow_runs (id TEXT PRIMARY KEY,name TEXT NOT NULL,state TEXT NOT NULL,cursor INTEGER NOT NULL,steps INTEGER NOT NULL,attempt INTEGER NOT NULL,ready INTEGER NOT NULL,updated INTEGER NOT NULL,created INTEGER NOT NULL,owner TEXT NOT NULL,job TEXT NOT NULL,version TEXT NOT NULL,definition TEXT NOT NULL)`,
			`CREATE TABLE IF NOT EXISTS _nb_workflow_trigger_receipts (event TEXT PRIMARY KEY,run TEXT NOT NULL)`,
			`CREATE INDEX IF NOT EXISTS _nb_workflow_schedule ON _nb_workflow_runs(state,ready)`,
			`CREATE INDEX IF NOT EXISTS _nb_workflow_updated ON _nb_workflow_runs(updated)`,
			`CREATE TABLE IF NOT EXISTS _nb_workflow_events (seq INTEGER PRIMARY KEY,run TEXT NOT NULL,at INTEGER NOT NULL,cursor INTEGER NOT NULL,kind TEXT NOT NULL,actor TEXT NOT NULL,detail TEXT NOT NULL,FOREIGN KEY(run) REFERENCES _nb_workflow_runs(id) ON DELETE CASCADE)`,
			`CREATE INDEX IF NOT EXISTS _nb_workflow_history ON _nb_workflow_events(run,seq)`,
			`CREATE TABLE IF NOT EXISTS _nb_workflow_outputs (run TEXT NOT NULL,step INTEGER NOT NULL,value TEXT NOT NULL,PRIMARY KEY(run,step),FOREIGN KEY(run) REFERENCES _nb_workflow_runs(id) ON DELETE CASCADE)`,
		} {
			if _, err := e.App.DB().NewQuery(q).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		g := e.Router.Group("/api/novabase/workflows").Bind(apis.RequireSuperuserAuth())
		g.GET("", p.list)
		g.POST("", p.start).Bind(apis.BodyLimit(128 << 10))
		g.GET("/{id}", p.detail)
		g.POST("/{id}/decision", p.decide).Bind(apis.BodyLimit(2 << 10))
		g.POST("/{id}/cancel", p.cancelRun).Bind(apis.BodyLimit(2 << 10))
		p.mu.Lock()
		ctx, cancel := context.WithCancel(context.Background())
		if p.cancel != nil {
			p.cancel()
		}
		p.cancel = cancel

		p.mu.Unlock()
		if core.Quiet(app) == nil {
			go p.loop(ctx)
		} else {
			app.Store().Set(quietEngine, func() { p.request(ctx, time.Time{}) })
			wakeOnJob := func(e *core.RecordEvent) error { signal(e.App); return e.Next() }
			app.OnRecordAfterUpdateSuccess(queues.JobsCollection).BindFunc(wakeOnJob)
			app.OnRecordAfterDeleteSuccess(queues.JobsCollection).BindFunc(wakeOnJob)
			p.request(ctx, time.Time{})
		}
		return e.Next()
	})
	app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error {
		p.mu.Lock()
		if p.cancel != nil {
			p.cancel()
		}
		p.mu.Unlock()
		return e.Next()
	})
	if core.Quiet(app) != nil {
		app.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{Priority: 950, Func: func(e *core.TerminateEvent) error { p.active.Wait(); return e.Next() }})
	}
	app.Store().Set("workflows.quiet.retention", core.QuietDataCron(app, false, "__nbWorkflowRetention__", "23 * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_workflow_runs WHERE state IN ('completed','failed','cancelled','rejected'))`, func() {
		_, err := app.DB().NewQuery(`DELETE FROM _nb_workflow_runs WHERE id IN (SELECT id FROM _nb_workflow_runs WHERE state IN ('completed','failed','cancelled','rejected') AND updated < {:cut} ORDER BY updated LIMIT 500)`).Bind(dbx.Params{"cut": time.Now().Add(-30 * 24 * time.Hour).UnixMilli()}).Execute()
		if err != nil {
			app.Logger().Warn("workflow history retention failed", "error", err)
		}
	}))
}

const columns = `id,name,state,cursor,steps,attempt,ready,updated,created,owner,job,version,definition`

func checkedRun(tx core.App, id string) (runRow, error) {
	var r runRow
	err := tx.DB().NewQuery(`SELECT ` + columns + ` FROM _nb_workflow_runs WHERE id={:id}`).Bind(dbx.Params{"id": id}).One(&r)
	return r, err
}
func logStep(tx core.App, r runRow, kind, actor, detail string) error {
	_, err := tx.DB().NewQuery(`INSERT INTO _nb_workflow_events(run,at,cursor,kind,actor,detail) VALUES ({:id},{:at},{:cursor},{:kind},{:actor},{:detail})`).Bind(dbx.Params{"id": r.ID, "at": time.Now().UnixMilli(), "cursor": r.Cursor, "kind": kind, "actor": actor, "detail": detail}).Execute()
	return err
}
func state(tx core.App, r runRow, next string, advance bool, ready int64, attempt int, job string) error {
	cursor := r.Cursor
	if advance {
		cursor++
		attempt = 0
		job = ""
		if cursor == r.Steps {
			next = "completed"
		}
	}
	set, err := tx.DB().NewQuery(`UPDATE _nb_workflow_runs SET state={:state},cursor={:cursor},ready={:ready},updated={:now},attempt={:attempt},job={:job},version={:version} WHERE id={:id} AND version={:previous}`).Bind(dbx.Params{
		"state": next, "cursor": cursor, "ready": ready, "now": time.Now().UnixMilli(), "attempt": attempt, "job": job, "version": security.RandomString(24), "id": r.ID, "previous": r.Version}).Execute()
	if err != nil {
		return err
	}
	n, err := set.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errChanged
	}
	return nil
}

func (p *engine) start(e *core.RequestEvent) error {
	var d definition
	if e.BindBody(&d) != nil || !d.validate() {
		return e.BadRequestError("Supply a name and 1 to 32 valid workflow steps.", nil)
	}
	serial, err := json.Marshal(d)
	if err != nil {
		return e.BadRequestError("Invalid workflow definition.", nil)
	}
	id := security.RandomString(24)
	now := time.Now().UnixMilli()
	err = e.App.RunInTransaction(func(tx core.App) error {
		var n int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_workflow_runs WHERE state NOT IN ('completed','failed','cancelled','rejected')`).Row(&n); err != nil {
			return err
		}
		if n >= maxActive {
			return errCapacity
		}
		_, err := tx.DB().NewQuery(`INSERT INTO _nb_workflow_runs VALUES ({:id},{:name},'ready',0,{:steps},0,{:now},{:now},{:now},{:owner},'',{:version},{:definition})`).Bind(dbx.Params{"id": id, "name": d.Name, "steps": len(d.Steps), "now": now, "owner": e.Auth.Id, "version": security.RandomString(24), "definition": string(serial)}).Execute()
		if err != nil {
			return err
		}
		return logStep(tx, runRow{ID: id}, "started", e.Auth.Id, "")
	})
	if errors.Is(err, errCapacity) {
		return e.Error(409, "Too many active workflows.", nil)
	}
	if err != nil {
		return err
	}
	signal(e.App)
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(201, map[string]string{"id": id})
}
func (p *engine) list(e *core.RequestEvent) error {
	rows := []runRow{}
	if err := e.App.DB().NewQuery(`SELECT ` + columns + ` FROM _nb_workflow_runs ORDER BY updated DESC,id DESC LIMIT 100`).All(&rows); err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(200, map[string]any{"runs": rows})
}
func (p *engine) detail(e *core.RequestEvent) error {
	if !idPattern.MatchString(e.Request.PathValue("id")) {
		return e.NotFoundError("", nil)
	}
	var r runRow
	var history = []entry{}
	var d definition
	err := e.App.RunInTransaction(func(tx core.App) error {
		var err error
		r, err = checkedRun(tx, e.Request.PathValue("id"))
		if err != nil {
			return err
		}
		return tx.DB().NewQuery(`SELECT at,cursor,kind,actor,detail FROM _nb_workflow_events WHERE run={:id} ORDER BY seq LIMIT 400`).Bind(dbx.Params{"id": r.ID}).All(&history)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("", nil)
	}
	if err != nil {
		return err
	}
	if err = json.Unmarshal([]byte(r.Definition), &d); err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(200, map[string]any{"run": r, "definition": d, "history": history})
}
func (p *engine) decide(e *core.RequestEvent) error    { return p.adminTransition(e, false) }
func (p *engine) cancelRun(e *core.RequestEvent) error { return p.adminTransition(e, true) }
func (p *engine) adminTransition(e *core.RequestEvent, cancel bool) error {
	var input struct {
		Version  string `json:"version"`
		Decision string `json:"decision"`
	}
	if e.BindBody(&input) != nil || !idPattern.MatchString(input.Version) || (!cancel && input.Decision != "approve" && input.Decision != "reject") {
		return e.BadRequestError("Supply the current version and a valid decision.", nil)
	}
	err := e.App.RunInTransaction(func(tx core.App) error {
		r, err := checkedRun(tx, e.Request.PathValue("id"))
		if err != nil {
			return err
		}
		if r.Version != input.Version {
			return errChanged
		}
		next, kind := "", ""
		advance := false
		if cancel {
			if strings.Contains("|completed|failed|cancelled|rejected|", "|"+r.State+"|") {
				return errChanged
			}
			next, kind = "cancelled", "cancelled"
		} else {
			if r.State != "approval" {
				return errChanged
			}
			if input.Decision == "reject" {
				next, kind = "rejected", "rejected"
			} else {
				next, kind, advance = "ready", "approved", true
			}
		}
		if err := state(tx, r, next, advance, time.Now().UnixMilli(), r.Attempt, r.Job); err != nil {
			return err
		}
		return logStep(tx, r, kind, e.Auth.Id, "")
	})
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("", nil)
	}
	if errors.Is(err, errChanged) {
		return e.Error(409, "Workflow state changed. Refresh and review it again.", nil)
	}
	if err != nil {
		return err
	}
	signal(e.App)
	return e.NoContent(204)
}

func (p *engine) loop(ctx context.Context) {
	t := time.NewTicker(400 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		p.pump(ctx)
	}
}

const quietEngine = "workflows.dispatch"

func signal(app core.App) {
	if core.Quiet(app) == nil {
		return
	}
	if fn, ok := app.Store().Get(quietEngine).(func()); ok {
		fn()
	}
}

func (p *engine) request(ctx context.Context, due time.Time) {
	if ctx.Err() != nil {
		return
	}
	core.Quiet(p.app).Scheduler.Request(quietEngine, due, func() {
		if ctx.Err() != nil || !p.app.IsBootstrapped() {
			return
		}
		if !p.pump(ctx) {
			p.request(ctx, time.Now().Add(time.Second))
			return
		}
		var next sql.NullInt64
		if wake, ok := p.app.Store().Get("workflows.quiet.retention").(func()); ok {
			wake()
		}
		err := p.app.DB().NewQuery(`SELECT MIN(ready) FROM _nb_workflow_runs WHERE state IN ('ready','sleeping','running') OR (state='queue' AND NOT EXISTS(SELECT 1 FROM _nb_jobs WHERE id=_nb_workflow_runs.job AND status NOT IN ('done','dead')))`).Row(&next)
		if err != nil {
			p.request(ctx, time.Now().Add(time.Second))
			return
		}
		if next.Valid {
			at := time.UnixMilli(next.Int64)
			if !at.After(time.Now()) {
				at = time.Time{}
			}
			p.request(ctx, at)
		}
	})
}

func (p *engine) pump(ctx context.Context) bool {
	if !p.app.IsBootstrapped() {
		return false
	}

	for i := 0; i < 4; i++ {
		worker := false
		select {
		case p.workers <- struct{}{}:
			worker = true
		default:
		}
		r, s, call, err := p.tick(worker)
		if worker && !call {
			<-p.workers
		}
		if err != nil {
			if worker && call {
				<-p.workers
			}
			p.app.Logger().Error("workflow scheduler failed", "error", err)
			return false
		}
		if r.ID == "" {
			break
		}
		if call {
			p.active.Add(1)
			go func() { defer p.active.Done(); defer func() { <-p.workers; signal(p.app) }(); p.execute(ctx, r, s) }()
		}
	}
	return true
}

func (p *engine) tick(worker bool) (r runRow, s step, call bool, err error) {
	now := time.Now().UnixMilli()
	err = p.app.RunInTransaction(func(tx core.App) error {
		filter := `state IN ('ready','sleeping','running','queue') AND ready<={:now}`
		if core.Quiet(p.app) != nil {
			filter = `(state IN ('ready','sleeping','running') AND ready<={:now}) OR (state='queue' AND NOT EXISTS(SELECT 1 FROM _nb_jobs WHERE id=_nb_workflow_runs.job AND status NOT IN ('done','dead')))`
		}
		err := tx.DB().NewQuery(`SELECT ` + columns + ` FROM _nb_workflow_runs WHERE ` + filter + ` ORDER BY ready,id LIMIT 1`).Bind(dbx.Params{"now": now}).One(&r)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var d definition
		if json.Unmarshal([]byte(r.Definition), &d) != nil || r.Cursor < 0 || r.Cursor >= len(d.Steps) || !d.validate() {
			return state(tx, r, "failed", false, now, r.Attempt, r.Job)
		}
		s = d.Steps[r.Cursor]
		if s.Kind == "function" && !worker && r.State != "sleeping" && r.State != "queue" {
			// Keep timers and jobs from being starved by a ready function.
			return state(tx, r, r.State, false, now+500, r.Attempt, r.Job)
		}
		if r.State == "sleeping" {
			if err := logStep(tx, r, "timer_elapsed", "", ""); err != nil {
				return err
			}
			return state(tx, r, "ready", true, now, 0, "")
		}
		if r.State == "queue" {
			job, err := tx.FindRecordById(queues.JobsCollection, r.Job)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && job.GetString("status") == "dead") {
				if err := logStep(tx, r, "queue_failed", "", ""); err != nil {
					return err
				}
				return state(tx, r, "failed", false, now, r.Attempt, r.Job)
			}
			if err != nil {
				return err
			}
			if job.GetString("status") == "done" {
				if !validOutput(job.GetString("result")) {
					if err := logStep(tx, r, "queue_output_invalid", "", "Queue output was larger than the workflow limit or was not valid JSON."); err != nil {
						return err
					}
					return state(tx, r, "failed", false, now, r.Attempt, r.Job)
				}
				if err := putOutput(tx, r, job.GetString("result")); err != nil {
					return err
				}
				if err := logStep(tx, r, "queue_completed", "", ""); err != nil {
					return err
				}
				return state(tx, r, "ready", true, now, 0, "")
			}
			return state(tx, r, "queue", false, now+2000, r.Attempt, r.Job)
		}
		switch s.Kind {
		case "wait":
			if err := logStep(tx, r, "timer_started", "", ""); err != nil {
				return err
			}
			return state(tx, r, "sleeping", false, now+1000*int64(s.Seconds), 0, "")
		case "approval":
			if err := logStep(tx, r, "approval_requested", "", ""); err != nil {
				return err
			}
			return state(tx, r, "approval", false, 0, 0, "")
		case "queue":
			config, err := tx.FindFirstRecordByData(queues.QueuesCollection, "name", s.Target)
			if errors.Is(err, sql.ErrNoRows) {
				if err := logStep(tx, r, "queue_missing", "", ""); err != nil {
					return err
				}
				return state(tx, r, "failed", false, now, 0, "")
			}
			if err != nil {
				return err
			}
			body, err := payload(tx, r, d)
			if err != nil {
				return err
			}
			job, err := queues.EnqueueConfigured(tx, config, body, queues.Options{DedupeKey: r.ID + ":" + s.Name})
			if err != nil {
				return err
			}
			if err := logStep(tx, r, "queue_started", "", job.Id); err != nil {
				return err
			}
			return state(tx, r, "queue", false, now+400, 0, job.Id)
		case "function":
			if r.Attempt >= s.Attempts {
				if err := logStep(tx, r, "attempts_exhausted", "", ""); err != nil {
					return err
				}
				return state(tx, r, "failed", false, now, r.Attempt, "")
			}
			if err := logStep(tx, r, "function_started", "", ""); err != nil {
				return err
			}
			if err := state(tx, r, "running", false, now+lease.Milliseconds(), r.Attempt+1, ""); err != nil {
				return err
			}
			r, err = checkedRun(tx, r.ID)
			call = err == nil
			return err
		}
		return errors.New("unsupported workflow step")
	})
	return
}

func validOutput(raw string) bool {
	return raw == "" || (len(raw) <= maxOutput && json.Valid([]byte(raw)))
}

func putOutput(tx core.App, r runRow, raw string) error {
	if raw == "" {
		raw = "null"
	}
	_, err := tx.DB().NewQuery(`INSERT INTO _nb_workflow_outputs(run,step,value) VALUES({:run},{:step},{:value})`).Bind(dbx.Params{"run": r.ID, "step": r.Cursor, "value": raw}).Execute()
	return err
}

func payload(app core.App, r runRow, d definition) (map[string]any, error) {
	var input, previous any
	_ = json.Unmarshal(d.Input, &input) // the enclosing definition already validated the raw JSON
	var raw string
	err := app.DB().NewQuery(`SELECT value FROM _nb_workflow_outputs WHERE run={:run} AND step< {:step} ORDER BY step DESC LIMIT 1`).Bind(dbx.Params{"run": r.ID, "step": r.Cursor}).Row(&raw)
	if err == nil {
		if err := json.Unmarshal([]byte(raw), &previous); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return map[string]any{"runId": r.ID, "stepId": r.ID + ":" + d.Steps[r.Cursor].Name, "step": d.Steps[r.Cursor].Name, "attempt": r.Attempt, "input": input, "previous": previous}, nil
}

func (p *engine) execute(ctx context.Context, r runRow, s step) {
	var d definition
	var value any
	err := json.Unmarshal([]byte(r.Definition), &d)
	if err == nil {
		var body map[string]any
		body, err = payload(p.app, r, d)
		if err == nil {
			value, err = functions.InvokeChecked(p.app, s.Target, body)
		}
	}
	if ctx.Err() != nil {
		return
	}
	detail, output := "", "null"
	if err == nil {
		raw, encodeErr := json.Marshal(value)
		// The next function or queue can consume a bounded value; the audit
		// history deliberately never includes output data or raw errors.
		output = string(raw)
		if encodeErr != nil || len(raw) > maxOutput {
			err = errors.New("workflow function output exceeds limit")
		}
	}
	if err != nil {
		detail = "Function execution failed; check its implementation, then retry as needed."
	}
	err = p.app.RunInTransaction(func(tx core.App) error {
		current, failure := checkedRun(tx, r.ID)
		if failure != nil {
			return failure
		}
		if current.Version != r.Version || current.State != "running" {
			return nil
		}
		now := time.Now().UnixMilli()
		if err == nil {
			if e := putOutput(tx, r, output); e != nil {
				return e
			}
			if e := logStep(tx, r, "function_completed", "", ""); e != nil {
				return e
			}
			return state(tx, r, "ready", true, now, 0, "")
		}
		if e := logStep(tx, r, "function_failed", "", detail); e != nil {
			return e
		}
		if r.Attempt >= s.Attempts {
			return state(tx, r, "failed", false, now, r.Attempt, "")
		}
		return state(tx, r, "ready", false, now+(1000<<min(r.Attempt-1, 7)), r.Attempt, "")
	})
	if err != nil {
		p.app.Logger().Error("workflow function status persist failed", "id", r.ID, "error", err)
	}
}
