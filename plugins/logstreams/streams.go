// Package logstreams ships a privacy-minimized projection of persisted NovaBase logs.
package logstreams

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

const (
	maxStreams = 12
	batchSize  = 200
	spoolLimit = 50000
	fileLimit  = 256
)

var validName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)

// Config deliberately does not expose generic log fields or HTTP credentials.
// An endpoint must be an exact HTTPS URL listed by the deployment operator.
type Config struct {
	Enabled     bool   `json:"enabled"`
	Destination string `json:"destination"` // "file" or "https"
	Endpoint    string `json:"endpoint,omitempty"`
	MinLevel    int    `json:"minLevel"`
	Kind        string `json:"kind,omitempty"`      // empty, request, or application
	MinStatus   int    `json:"minStatus,omitempty"` // only for request logs
}

type entry struct {
	Seq      int64  `db:"seq" json:"sequence"`
	Level    int    `db:"level" json:"level"`
	Kind     string `db:"kind" json:"kind"`
	Status   int    `db:"status" json:"status,omitempty"`
	Method   string `db:"method" json:"method,omitempty"`
	Captured string `db:"captured" json:"capturedUtc"`
}

type stream struct {
	Name         string `db:"name" json:"name"`
	Config       string `db:"config" json:"-"`
	Cursor       int64  `db:"cursor" json:"cursor"`
	Epoch        string `db:"epoch" json:"-"`
	Attempts     int    `db:"attempts" json:"consecutiveFailures"`
	Next         int64  `db:"next" json:"nextAttemptUnix"`
	Last         int64  `db:"last" json:"lastSuccessUnix"`
	State        string `db:"state" json:"state"`
	Dropped      int64  `db:"dropped" json:"expiredEvents"`
	BatchEnd     int64  `db:"batch_end" json:"-"`
	BatchBody    string `db:"batch_body" json:"-"`
	BatchDropped int64  `db:"batch_dropped" json:"-"`
}

type view struct {
	stream
	Config Config `json:"config"`
}

type service struct {
	app       core.App
	allow     map[string]bool
	client    *http.Client
	mu        sync.Mutex
	pruneWake func()
}

func Register(app core.App, allowedURLs string) error {
	allow := map[string]bool{}
	for part := range strings.SplitSeq(allowedURLs, ",") {
		if part = strings.TrimSpace(part); part != "" {
			if !validEndpoint(part) {
				return errors.New("NOVABASE_LOG_STREAM_ENDPOINTS must list exact HTTPS URLs without credentials, query strings or fragments")
			}
			allow[part] = true
		}
	}
	p := &service{app: app, allow: allow, client: httpClient()}
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return p.ensure()
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		g := e.Router.Group("/api/novabase/log-streams").Bind(apis.RequireSuperuserAuth(), apis.SkipSuccessActivityLog())
		g.GET("", p.list)
		g.PUT("/{name}", p.save).Bind(apis.BodyLimit(8 << 10))
		g.DELETE("/{name}", p.remove)
		g.POST("/{name}/run", p.runHTTP)
		p.request(time.Time{})
		return e.Next()
	})
	if core.Quiet(app) == nil {
		app.Cron().MustAdd("__nbLogStreams__", "* * * * *", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			if err := p.tick(ctx); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				app.Logger().Warn("Log stream housekeeping failed")
			}
		})
	} else {
		p.pruneWake = core.QuietDataCron(app, true, "__nbLogSpoolCleanup__", "7 * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_log_stream_spool)`, func() {
			if _, err := app.AuxDB().NewQuery("DELETE FROM _nb_log_stream_spool WHERE captured < datetime('now','-7 days')").Execute(); err != nil {
				app.Logger().Warn("Log spool cleanup failed")
			}
		})
		app.OnModelAfterCreateSuccess(core.LogsTableName).BindFunc(func(e *core.ModelEvent) error {
			p.request(time.Time{})
			p.pruneWake()
			return e.Next()
		})
	}
	return nil
}

func (p *service) request(at time.Time) {
	q := core.Quiet(p.app)
	if q == nil {
		return
	}
	q.Scheduler.Request("logstreams.send", at, p.runQuiet)
}

func (p *service) runQuiet() {
	if !p.app.IsBootstrapped() {
		return
	}
	var due sql.NullInt64
	next := func() error {
		return p.app.AuxDB().NewQuery(`SELECT MIN(next) FROM _nb_log_streams WHERE enabled=1 AND (batch_end>0 OR EXISTS(SELECT 1 FROM _nb_log_stream_spool WHERE seq>cursor))`).Row(&due)
	}
	if err := next(); err != nil {
		p.request(time.Now().Add(time.Second))
		return
	}
	if !due.Valid {
		return
	}
	if at := time.Unix(due.Int64, 0); at.After(time.Now()) {
		p.request(at)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	err := p.tick(ctx)
	cancel()
	if err != nil {
		p.app.Logger().Warn("Log stream housekeeping failed")
	}
	if err := next(); err != nil {
		p.request(time.Now().Add(time.Second))
		return
	}
	if due.Valid {
		p.request(maxTime(time.Unix(due.Int64, 0), time.Now().Add(time.Second)))
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func httpClient() *http.Client {
	// Ignore proxies and never follow redirects. Only operator-pinned targets get logs.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func validEndpoint(s string) bool {
	u, err := url.Parse(s)
	return len(s) <= 512 && err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && !strings.Contains(s, "#")
}

func (p *service) ensure() error {
	_, err := p.app.AuxDB().NewQuery(`
   CREATE TABLE IF NOT EXISTS _nb_log_streams (
    name TEXT PRIMARY KEY, enabled INTEGER NOT NULL, config TEXT NOT NULL, epoch TEXT NOT NULL,
    cursor INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0, next INTEGER NOT NULL DEFAULT 0,
    last INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL DEFAULT 'pending', dropped INTEGER NOT NULL DEFAULT 0,
    batch_end INTEGER NOT NULL DEFAULT 0, batch_body TEXT NOT NULL DEFAULT '', batch_dropped INTEGER NOT NULL DEFAULT 0
   );
   CREATE TABLE IF NOT EXISTS _nb_log_stream_spool (
    seq INTEGER PRIMARY KEY AUTOINCREMENT, level INTEGER NOT NULL, kind TEXT NOT NULL,
    status INTEGER NOT NULL, method TEXT NOT NULL, captured TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
   );
   CREATE INDEX IF NOT EXISTS idx_nb_log_stream_spool_age ON _nb_log_stream_spool(captured);
   CREATE TRIGGER IF NOT EXISTS nb_log_stream_capture_v1 AFTER INSERT ON _logs
   WHEN EXISTS (SELECT 1 FROM _nb_log_streams WHERE enabled = 1)
   BEGIN
    INSERT INTO _nb_log_stream_spool (level,kind,status,method) VALUES (
     NEW.level,
     CASE WHEN json_valid(NEW.data) AND json_extract(NEW.data,'$.type') = 'request' THEN 'request' ELSE 'application' END,
     CASE WHEN json_valid(NEW.data) AND json_extract(NEW.data,'$.type') = 'request'
       AND json_type(NEW.data,'$.status') = 'integer' AND json_extract(NEW.data,'$.status') BETWEEN 100 AND 599
       THEN json_extract(NEW.data,'$.status') ELSE 0 END,
     CASE WHEN json_valid(NEW.data) AND json_extract(NEW.data,'$.type') = 'request'
       AND json_extract(NEW.data,'$.method') IN ('GET','HEAD','POST','PATCH','PUT','DELETE','OPTIONS','CONNECT','TRACE')
       THEN json_extract(NEW.data,'$.method') ELSE '' END
    );
    DELETE FROM _nb_log_stream_spool WHERE seq <= last_insert_rowid() - 50000 AND last_insert_rowid() % 512 = 0;
   END;`).Execute()
	return err
}

const selectStreams = `SELECT name,config,cursor,epoch,attempts,next,last,state,dropped,batch_end,batch_body,batch_dropped FROM _nb_log_streams`

func (p *service) list(e *core.RequestEvent) error {
	rows := []stream{}
	if err := p.app.AuxDB().NewQuery(selectStreams + " ORDER BY name").All(&rows); err != nil {
		return err
	}
	result := make([]view, 0, len(rows))
	for _, s := range rows {
		var cfg Config
		if err := json.Unmarshal([]byte(s.Config), &cfg); err != nil {
			return err
		}
		result = append(result, view{s, cfg})
	}
	return e.JSON(http.StatusOK, map[string]any{"streams": result, "logRetentionEnabled": e.App.Settings().Logs.MaxDays > 0, "spoolLimit": spoolLimit, "filesPerStream": fileLimit})
}

func (p *service) validate(c Config) error {
	switch c.Destination {
	case "file":
		if c.Endpoint != "" {
			return errors.New("A file stream cannot have an endpoint.")
		}
	case "https":
		if !p.allow[c.Endpoint] {
			return errors.New("Choose a URL listed in the server operator's NOVABASE_LOG_STREAM_ENDPOINTS.")
		}
	default:
		return errors.New("Choose file or https as a destination.")
	}
	if c.MinLevel < -8 || c.MinLevel > 24 {
		return errors.New("Minimum level must be between -8 and 24.")
	}
	if c.Kind != "" && c.Kind != "request" && c.Kind != "application" {
		return errors.New("Choose request, application, or both log types.")
	}
	if c.MinStatus != 0 && (c.Kind != "request" || c.MinStatus < 100 || c.MinStatus > 599) {
		return errors.New("A minimum HTTP status between 100 and 599 requires request logs.")
	}
	return nil
}

func (p *service) save(e *core.RequestEvent) error {
	name := e.Request.PathValue("name")
	if !validName.MatchString(name) {
		return e.BadRequestError("Use a lowercase stream name with letters, numbers or hyphens.", nil)
	}
	var cfg Config
	if err := e.BindBody(&cfg); err != nil {
		return e.BadRequestError("Invalid stream configuration.", nil)
	}
	if err := p.validate(cfg); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	if !p.mu.TryLock() {
		return e.Error(http.StatusConflict, "A log stream operation is already running. Please try again.", nil)
	}
	defer p.mu.Unlock()
	s, err := p.load(name)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if errors.Is(err, sql.ErrNoRows) {
		var count int
		if err := p.app.AuxDB().NewQuery("SELECT count(*) FROM _nb_log_streams").Row(&count); err != nil {
			return err
		}
		if count >= maxStreams {
			return e.BadRequestError("This server allows up to twelve log streams.", nil)
		}
	}
	// A changed destination must not receive data queued for the previous destination.
	if s.Epoch != "" {
		var previous Config
		if err := json.Unmarshal([]byte(s.Config), &previous); err != nil {
			return err
		}
		if previous.Destination != cfg.Destination || previous.Endpoint != cfg.Endpoint {
			s.Epoch = ""
		}
	}
	if s.Epoch == "" {
		s.Epoch = core.GenerateDefaultRandomId()
		if err := p.app.AuxDB().NewQuery("SELECT coalesce((SELECT seq FROM sqlite_sequence WHERE name='_nb_log_stream_spool'),0)").Row(&s.Cursor); err != nil {
			return err
		}
		s.Dropped, s.Last, s.BatchEnd, s.BatchDropped, s.BatchBody = 0, 0, 0, 0, ""
	}
	raw, _ := json.Marshal(cfg)
	_, err = p.app.AuxDB().NewQuery(`INSERT INTO _nb_log_streams(name, enabled, config, epoch, cursor, attempts, next,last,state,dropped,batch_end,batch_body,batch_dropped)
  VALUES ({:n},{:e},{:c},{:p},{:s},0,0,{:l},'pending',{:d},{:be},{:bb},{:bd}) ON CONFLICT(name) DO UPDATE SET enabled=excluded.enabled,config=excluded.config,epoch=excluded.epoch,
  cursor=excluded.cursor,attempts=0,next=0,last=excluded.last,state='pending',dropped=excluded.dropped,batch_end=excluded.batch_end,batch_body=excluded.batch_body,batch_dropped=excluded.batch_dropped`).Bind(dbx.Params{"n": name, "e": cfg.Enabled, "c": string(raw), "p": s.Epoch, "s": s.Cursor, "l": s.Last, "d": s.Dropped, "be": s.BatchEnd, "bb": s.BatchBody, "bd": s.BatchDropped}).Execute()
	if err != nil {
		return err
	}
	p.request(time.Time{})
	return e.JSON(http.StatusOK, map[string]any{"name": name, "config": cfg})
}

func (p *service) remove(e *core.RequestEvent) error {
	if !p.mu.TryLock() {
		return e.Error(http.StatusConflict, "A log stream operation is already running. Please try again.", nil)
	}
	defer p.mu.Unlock()
	_, err := p.app.AuxDB().Delete("_nb_log_streams", dbx.HashExp{"name": e.Request.PathValue("name")}).Execute()
	if err != nil {
		return err
	}
	return e.NoContent(http.StatusNoContent)
}

func (p *service) load(name string) (stream, error) {
	var s stream
	err := p.app.AuxDB().NewQuery(selectStreams + " WHERE name={:name}").Bind(dbx.Params{"name": name}).One(&s)
	return s, err
}

func (p *service) runHTTP(e *core.RequestEvent) error {
	if !p.mu.TryLock() {
		return e.Error(http.StatusConflict, "A log stream operation is already running. Please try again.", nil)
	}
	defer p.mu.Unlock()
	s, err := p.load(e.Request.PathValue("name"))
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Log stream not found.", nil)
	}
	if err != nil {
		return err
	}
	if err := p.deliver(e.Request.Context(), s, time.Now()); err != nil {
		return err
	}
	s, err = p.load(s.Name)
	if err != nil {
		return err
	}
	return e.JSON(http.StatusOK, s)
}

func (p *service) tick(ctx context.Context) error {
	if !p.mu.TryLock() {
		return nil
	}
	defer p.mu.Unlock()
	if core.Quiet(p.app) == nil {
		if _, err := p.app.AuxDB().NewQuery("DELETE FROM _nb_log_stream_spool WHERE captured < datetime('now','-7 days')").Execute(); err != nil {
			return err
		}
	}
	now := time.Now()
	var rows []stream
	if err := p.app.AuxDB().NewQuery(selectStreams + " WHERE enabled=1 AND next <= {:now} ORDER BY last, name").Bind(dbx.Params{"now": now.Unix()}).All(&rows); err != nil {
		return err
	}
	var errs error
	for _, s := range rows {
		if err := ctx.Err(); err != nil {
			return errors.Join(errs, err)
		}
		errs = errors.Join(errs, p.deliver(ctx, s, now))
	}
	return errs
}

func (p *service) deliver(ctx context.Context, s stream, now time.Time) error {
	var cfg Config
	if err := json.Unmarshal([]byte(s.Config), &cfg); err != nil {
		return err
	}
	if !cfg.Enabled {
		return nil
	}
	if s.BatchEnd == 0 {
		var rows []entry
		if err := p.app.AuxDB().NewQuery(`SELECT seq,level,kind,status,method,replace(captured,' ','T') || 'Z' AS captured FROM _nb_log_stream_spool
  WHERE seq > {:cursor} ORDER BY seq LIMIT {:batch}`).Bind(dbx.Params{"cursor": s.Cursor, "batch": batchSize}).All(&rows); err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		s.BatchEnd = rows[len(rows)-1].Seq
		s.BatchDropped = max(0, rows[0].Seq-s.Cursor-1)
		// Bounds and redaction happen at ingestion, so no untrusted log text is ever loaded here.
		payload := new(bytes.Buffer)
		enc := json.NewEncoder(payload)
		for _, r := range rows {
			if r.Level >= cfg.MinLevel && (cfg.Kind == "" || cfg.Kind == r.Kind) && r.Status >= cfg.MinStatus {
				if err := enc.Encode(r); err != nil {
					return err
				}
			}
		}
		s.BatchBody = payload.String()
		// Preserve the exact payload and idempotency key across retries, even if
		// additional logs arrive, rows expire or filters change in the meantime.
		if s.BatchBody != "" {
			if _, err := p.app.AuxDB().Update("_nb_log_streams", dbx.Params{"batch_end": s.BatchEnd, "batch_body": s.BatchBody, "batch_dropped": s.BatchDropped}, dbx.HashExp{"name": s.Name}).Execute(); err != nil {
				return err
			}
		}
	}
	state := "delivered"
	id := fmt.Sprintf("%s-%020d", s.Epoch, s.BatchEnd)
	if s.BatchBody != "" {
		if cfg.Destination == "file" {
			if err := p.writeFile(s.Name, id, []byte(s.BatchBody)); err != nil {
				state = "file_error"
			}
		} else {
			state = p.post(ctx, cfg.Endpoint, id, strings.NewReader(s.BatchBody))
		}
	}
	values := dbx.Params{"state": state}
	if state == "delivered" {
		values["cursor"], values["attempts"], values["next"], values["last"] = s.BatchEnd, 0, 0, now.Unix()
		values["dropped"] = s.Dropped + s.BatchDropped
		values["batch_end"], values["batch_body"], values["batch_dropped"] = 0, "", 0
	} else {
		attempts := min(s.Attempts+1, 60)
		values["attempts"], values["next"] = attempts, now.Add(time.Minute<<min(attempts-1, 6)).Unix()
	}
	_, err := p.app.AuxDB().Update("_nb_log_streams", values, dbx.HashExp{"name": s.Name}).Execute()
	return err
}

func (p *service) post(ctx context.Context, endpoint, id string, payload io.Reader) string {
	if !p.allow[endpoint] {
		return "endpoint_not_allowed"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, payload)
	if err != nil {
		return "endpoint_error"
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	req.Header.Set("Idempotency-Key", id)
	resp, err := p.client.Do(req)
	if err != nil {
		return "endpoint_unreachable"
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Sprintf("http_%d", resp.StatusCode)
	}
	return "delivered"
}

var outputName = regexp.MustCompile(`^[a-z0-9]{15}-[0-9]{20}\.ndjson$`)

func (p *service) writeFile(stream, id string, raw []byte) error {
	root, err := os.OpenRoot(p.app.DataDir())
	if err != nil {
		return err
	}
	defer root.Close()
	dir := filepath.Join("log_streams", stream)
	if err := root.MkdirAll(dir, 0700); err != nil {
		return err
	}
	dirRoot, err := root.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer dirRoot.Close()
	f, err := dirRoot.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && outputName.MatchString(e.Name()) && e.Name() != id+".ndjson" {
			names = append(names, e.Name())
		}
	}
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(a[16:], b[16:]) })
	for len(names) >= fileLimit {
		if err := dirRoot.Remove(names[0]); err != nil {
			return err
		}
		names = names[1:]
	}
	if _, err := dirRoot.Stat(id + ".ndjson"); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temp := id + ".tmp"
	if err := dirRoot.Remove(temp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := dirRoot.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer dirRoot.Remove(temp)
	_, err = file.Write(raw)
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err != nil {
		return err
	}
	return dirRoot.Rename(temp, id+".ndjson")
}
