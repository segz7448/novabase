// Package novaworkers runs capability-scoped JavaScript handlers, stores
// atomic room state in SQLite, and routes traffic to immutable releases.
package novaworkers

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

const (
	AdminBase   = "/api/novabase/workers"
	RoomBase    = "/api/novabase/worker-rooms"
	WorkerBase  = "/api/novabase/worker-run"
	maxCode     = 128 << 10
	maxRequest  = 128 << 10
	maxResponse = 128 << 10
)

var (
	nameRE      = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)
	aliasRE     = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,31}$`)
	keyRE       = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/-]{0,127}$`)
	commandIDRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	idRE        = regexp.MustCompile(`^[a-zA-Z0-9_]{1,64}$`)
	pathPartRE  = regexp.MustCompile(`^[a-zA-Z0-9._~-]{1,128}$`)
)

var methods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}

type Route struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

type Binding struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"` // sqlite, storage, or queue
	QueueID string `json:"queueId,omitempty"`
}

type Config struct {
	Access         string    `json:"access"`                   // disabled, public, authenticated
	AuthCollection string    `json:"authCollection,omitempty"` // stable collection ID
	Rooms          string    `json:"rooms"`                    // disabled, private, shared
	Routes         []Route   `json:"routes"`
	Bindings       []Binding `json:"bindings"`
}

type workerRow struct {
	Name     string `db:"name" json:"name"`
	ConfRaw  string `db:"config" json:"-"`
	Revision int    `db:"revision" json:"revision"`
	Primary  int    `db:"primary_version" json:"primary"`
	Canary   int    `db:"canary_version" json:"canary"`
	Percent  int    `db:"canary_percent" json:"percent"`
	Updated  int64  `db:"updated" json:"updatedAt"`
	Config   Config `db:"-" json:"config"`
}

type releaseRow struct {
	Version int    `db:"version" json:"version"`
	SHA256  string `db:"sha256" json:"sha256"`
	Label   string `db:"label" json:"label"`
	Created int64  `db:"created" json:"createdAt"`
	Source  string `db:"source" json:"source,omitempty"`
}

type deploymentRow struct {
	Revision int    `db:"revision" json:"revision"`
	Primary  int    `db:"primary_version" json:"primary"`
	Canary   int    `db:"canary_version" json:"canary"`
	Percent  int    `db:"canary_percent" json:"percent"`
	Actor    string `db:"actor" json:"actor"`
	Action   string `db:"action" json:"action"`
	Created  int64  `db:"created" json:"createdAt"`
}

const schema = `
CREATE TABLE IF NOT EXISTS _nb_worker_apps (
 name TEXT PRIMARY KEY, config TEXT NOT NULL, revision INTEGER NOT NULL,
 primary_version INTEGER NOT NULL DEFAULT 0, canary_version INTEGER NOT NULL DEFAULT 0,
 canary_percent INTEGER NOT NULL DEFAULT 0, updated INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS _nb_worker_releases (
 worker TEXT NOT NULL REFERENCES _nb_worker_apps(name), version INTEGER NOT NULL,
 sha256 TEXT NOT NULL, label TEXT NOT NULL, source TEXT NOT NULL, created INTEGER NOT NULL,
 PRIMARY KEY(worker,version)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS _nb_worker_deployments (
 worker TEXT NOT NULL REFERENCES _nb_worker_apps(name), revision INTEGER NOT NULL,
 primary_version INTEGER NOT NULL, canary_version INTEGER NOT NULL, canary_percent INTEGER NOT NULL,
 actor TEXT NOT NULL, action TEXT NOT NULL, created INTEGER NOT NULL,
 PRIMARY KEY(worker,revision)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS _nb_worker_data (
 worker TEXT NOT NULL REFERENCES _nb_worker_apps(name), kind TEXT NOT NULL,
 binding TEXT NOT NULL, key TEXT NOT NULL, data TEXT NOT NULL,
 PRIMARY KEY(worker,kind,binding,key)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS _nb_worker_rooms (
 worker TEXT NOT NULL REFERENCES _nb_worker_apps(name), scope TEXT NOT NULL, room TEXT NOT NULL,
 state TEXT NOT NULL, revision INTEGER NOT NULL, updated INTEGER NOT NULL,
 PRIMARY KEY(worker,scope,room)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS _nb_worker_commands (
 worker TEXT NOT NULL, scope TEXT NOT NULL, room TEXT NOT NULL, actor TEXT NOT NULL,
 request_id TEXT NOT NULL, fingerprint TEXT NOT NULL, response TEXT NOT NULL, revision INTEGER NOT NULL,
 PRIMARY KEY(worker,scope,room,actor,request_id),
 FOREIGN KEY(worker,scope,room) REFERENCES _nb_worker_rooms(worker,scope,room) ON DELETE CASCADE
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_nb_worker_commands_revision ON _nb_worker_commands(worker,scope,room,revision);
`

type plugin struct {
	// Concurrent execution is bounded across all workers, independent of request goroutines.
	slots  chan struct{}
	meters meters
}

// Register installs the administration API even when execution is disabled.
// The command-line server opts in through NOVABASE_WORKERS=1.
func Register(app core.App, enableExecution bool) {
	p := &plugin{slots: make(chan struct{}, 16)}
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return app.RunInTransaction(func(tx core.App) error {
			_, err := tx.DB().NewQuery(schema).Execute()
			return err
		})
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		r := e.Router.Group(AdminBase).Bind(apis.RequireSuperuserAuth())
		r.GET("", func(e *core.RequestEvent) error { return listWorkers(e, enableExecution) })
		r.GET("/{worker}", p.getWorker)
		r.PUT("/{worker}", configureWorker).Bind(apis.BodyLimit(16 << 10))
		r.POST("/{worker}/releases", publishRelease).Bind(apis.BodyLimit(6*maxCode + 4096))
		r.GET("/{worker}/releases/{version}", getRelease)
		r.POST("/{worker}/deploy", deployRelease).Bind(apis.BodyLimit(2048))
		r.POST("/{worker}/rollback", rollbackRelease).Bind(apis.BodyLimit(2048))
		r.GET("/{worker}/rooms", listRooms)
		r.GET("/{worker}/rooms/{room}", inspectRoom)
		r.DELETE("/{worker}/rooms/{room}", removeRoom)
		if enableExecution {
			for _, method := range methods {
				e.Router.Route(method, WorkerBase+"/{worker}", p.serveWorker).Bind(apis.BodyLimit(maxRequest))
				e.Router.Route(method, WorkerBase+"/{worker}/{path...}", p.serveWorker).Bind(apis.BodyLimit(maxRequest))
			}
			e.Router.POST(RoomBase+"/{worker}/{room}/commands", p.serveRoom).Bind(apis.BodyLimit(maxRequest))
		}
		return e.Next()
	})
}

func lookup(ctx context.Context, app core.App, name string) (workerRow, error) {
	var row workerRow
	err := app.DB().NewQuery(`SELECT * FROM _nb_worker_apps WHERE name={:worker}`).WithContext(ctx).
		Bind(dbx.Params{"worker": name}).One(&row)
	if err == nil {
		err = json.Unmarshal([]byte(row.ConfRaw), &row.Config)
	}
	return row, err
}

func lookupRelease(ctx context.Context, app core.App, name string, version int) (releaseRow, error) {
	var row releaseRow
	err := app.DB().NewQuery(`SELECT version,sha256,label,source,created FROM _nb_worker_releases WHERE worker={:worker} AND version={:version}`).
		WithContext(ctx).Bind(dbx.Params{"worker": name, "version": version}).One(&row)
	return row, err
}

func (w workerRow) chooseRelease(subject string) int {
	if w.Canary != 0 && w.Percent > 0 {
		sum := sha256.Sum256([]byte(w.Name + "\x00" + subject))
		if int(binary.BigEndian.Uint64(sum[:8])%10000) < w.Percent*100 {
			return w.Canary
		}
	}
	return w.Primary
}

func (c Config) allow(e *core.RequestEvent) bool {
	switch c.Access {
	case "public":
		return true
	case "authenticated":
		return e.Auth != nil && !e.Auth.IsSuperuser() && e.Auth.Collection().Id == c.AuthCollection
	default:
		return false
	}
}

func (c Config) allowsRoute(method, path string) bool {
	if !validPath(path, false) {
		return false
	}
	for _, route := range c.Routes {
		if route.Method != "*" && route.Method != method && !(route.Method == "GET" && method == "HEAD") {
			continue
		}
		if route.Path == path || strings.HasSuffix(route.Path, "/*") && strings.HasPrefix(path, strings.TrimSuffix(route.Path, "*")) {
			return true
		}
	}
	return false
}

func validPath(path string, wildcard bool) bool {
	if path == "/" || wildcard && path == "/*" {
		return true
	}
	if !strings.HasPrefix(path, "/") || len(path) > 512 {
		return false
	}
	if wildcard {
		path = strings.TrimSuffix(path, "/*")
	}
	for _, p := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if p == "." || p == ".." || !pathPartRE.MatchString(p) {
			return false
		}
	}
	return true
}

func lookupError(e *core.RequestEvent, err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Worker or version not found.", nil)
	}
	return e.InternalServerError("Could not load worker data.", nil)
}

func uncached(e *core.RequestEvent) {
	e.Response.Header().Set("Cache-Control", "no-store")
}

func conflict(e *core.RequestEvent, message string) error {
	return e.Error(http.StatusConflict, message, nil)
}
