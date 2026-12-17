// Package scriptguard inventories and optionally pins scripts on served HTML pages.
package scriptguard

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

const (
	storeKey     = "__nb_scriptguard_v1__"
	maxPolicies  = 32
	maxApprovals = 128
	maxHTML      = 2 << 20
)

var appName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)
var assetPath = regexp.MustCompile(`^/[A-Za-z0-9_./~+-]{1,450}(\?[A-Za-z0-9_./~+=-]{1,100})?$`)
var assetHost = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]{1,5})?$`)

// Approval describes an inline script digest, or an exact external script URL
// with a pinned Subresource Integrity digest. Never use a URL with credentials.
type Approval struct {
	Source    string `json:"source,omitempty"`
	Integrity string `json:"integrity"`
}

type Policy struct {
	Mode     string     `json:"mode"` // off, report, enforce
	Approved []Approval `json:"approved"`
}

type policy struct {
	Policy
	sources map[string]string
	inline  map[string]bool
}

type policyMap map[string]*policy

type service struct {
	current atomic.Pointer[policyMap]
	writeMu sync.Mutex
	cacheMu sync.Mutex
	cache   map[string]string // last persisted page signature, at most 1024 pages
}

// Register adds Studio administration and enables the Static adapter on app.
func Register(app core.App) {
	p := &service{cache: map[string]string{}}
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if _, err := e.App.DB().NewQuery(`
    CREATE TABLE IF NOT EXISTS _nb_script_guard (app TEXT PRIMARY KEY, config TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS _nb_script_inventory (
      app TEXT NOT NULL, page TEXT NOT NULL, signature TEXT NOT NULL, details TEXT NOT NULL,
      seen INTEGER NOT NULL, PRIMARY KEY(app,page));
    CREATE INDEX IF NOT EXISTS idx_nb_script_inventory_seen ON _nb_script_inventory(app,seen);`).Execute(); err != nil {
			return err
		}
		if err := p.load(e.App); err != nil {
			return err
		}
		e.App.Store().Set(storeKey, p)
		return nil
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		g := e.Router.Group("/api/novabase/script-guard").Bind(apis.RequireSuperuserAuth(), apis.SkipSuccessActivityLog())
		g.GET("", p.list)
		g.GET("/{app}", p.get)
		g.PUT("/{app}", p.save).Bind(apis.BodyLimit(64 << 10))
		g.DELETE("/{app}", p.remove)
		return e.Next()
	})
}

func digest(raw string) bool {
	algorithm, value, ok := strings.Cut(raw, "-")
	if !ok {
		return false
	}
	expected := map[string]int{"sha256": 32, "sha384": 48, "sha512": 64}[algorithm]
	if expected == 0 || len(value) > 88 {
		return false
	}
	out, err := base64.StdEncoding.Strict().DecodeString(value)
	return err == nil && len(out) == expected && value == base64.StdEncoding.EncodeToString(out)
}

func safeSource(raw string) bool {
	if len(raw) > 600 || strings.Contains(raw, "//") && !strings.HasPrefix(raw, "https://") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" || u.ForceQuery || strings.ContainsAny(raw, "#@%\\") || !assetPath.MatchString(u.RequestURI()) {
		return false
	}
	for s := range strings.SplitSeq(u.Path, "/") {
		if s == "." || s == ".." {
			return false
		}
	}
	if strings.HasPrefix(raw, "/") {
		return u.Host == "" && !strings.HasPrefix(raw, "//")
	}
	return u.Scheme == "https" && u.Hostname() != "" && assetHost.MatchString(u.Host) && u.Port() != "0"
}

func compile(cfg Policy) (*policy, error) {
	if cfg.Mode != "off" && cfg.Mode != "report" && cfg.Mode != "enforce" {
		return nil, errors.New("Choose off, report or enforce.")
	}
	if len(cfg.Approved) > maxApprovals {
		return nil, errors.New("A site can have up to 128 script approvals.")
	}
	if cfg.Approved == nil {
		cfg.Approved = []Approval{}
	}
	p := &policy{Policy: cfg, sources: map[string]string{}, inline: map[string]bool{}}
	for _, a := range cfg.Approved {
		if !digest(a.Integrity) {
			return nil, errors.New("Each script needs a canonical SHA-256, SHA-384 or SHA-512 integrity digest.")
		}
		if a.Source == "" {
			if !strings.HasPrefix(a.Integrity, "sha256-") {
				return nil, errors.New("Inline script approvals use SHA-256.")
			}
			p.inline[a.Integrity] = true
			continue
		}
		if !safeSource(a.Source) || p.sources[a.Source] != "" {
			return nil, errors.New("External script approvals need a unique exact root-relative path or HTTPS URL, without credentials, escapes or fragments.")
		}
		p.sources[a.Source] = a.Integrity
	}
	return p, nil
}

func (p *service) load(app core.App) error {
	var rows []struct {
		App    string `db:"app"`
		Config string `db:"config"`
	}
	if err := app.DB().NewQuery(`SELECT app,config FROM _nb_script_guard LIMIT 33`).All(&rows); err != nil {
		return err
	}
	if len(rows) > maxPolicies {
		return errors.New("too many Script Guard policies")
	}
	out := policyMap{}
	for _, row := range rows {
		var cfg Policy
		if err := json.Unmarshal([]byte(row.Config), &cfg); err != nil {
			return err
		}
		c, err := compile(cfg)
		if err != nil || !appName.MatchString(row.App) {
			return fmt.Errorf("invalid stored Script Guard policy for app %q", row.App)
		}
		out[row.App] = c
	}
	p.current.Store(&out)
	return nil
}

func (p *service) list(e *core.RequestEvent) error {
	names := []string{"public"}
	for name := range *p.current.Load() {
		if name != "public" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return e.JSON(http.StatusOK, map[string]any{"apps": names, "maxHtmlBytes": maxHTML, "maxApprovals": maxApprovals})
}

func (p *service) get(e *core.RequestEvent) error {
	name := e.Request.PathValue("app")
	if !appName.MatchString(name) {
		return e.BadRequestError("Use a lowercase app slug.", nil)
	}
	cfg := Policy{Mode: "off", Approved: []Approval{}}
	if found := (*p.current.Load())[name]; found != nil {
		cfg = found.Policy
	}
	rows := []struct {
		Page    string          `db:"page" json:"page"`
		Details json.RawMessage `db:"details" json:"details"`
		Seen    int64           `db:"seen" json:"seenUnix"`
	}{}
	// SQLite uses text for details; scan into strings then forward only our stored JSON.
	var data []struct {
		Page    string `db:"page"`
		Details string `db:"details"`
		Seen    int64  `db:"seen"`
	}
	if err := e.App.DB().NewQuery(`SELECT page,details,seen FROM _nb_script_inventory WHERE app={:app} ORDER BY seen DESC,page LIMIT 25`).Bind(dbx.Params{"app": name}).All(&data); err != nil {
		return err
	}
	for _, d := range data {
		rows = append(rows, struct {
			Page    string          `db:"page" json:"page"`
			Details json.RawMessage `db:"details" json:"details"`
			Seen    int64           `db:"seen" json:"seenUnix"`
		}{d.Page, json.RawMessage(d.Details), d.Seen})
	}
	return e.JSON(http.StatusOK, map[string]any{"app": name, "policy": cfg, "pages": rows})
}

func (p *service) save(e *core.RequestEvent) error {
	name := e.Request.PathValue("app")
	if !appName.MatchString(name) {
		return e.BadRequestError("Use a lowercase app slug of up to 48 characters.", nil)
	}
	var cfg Policy
	if err := e.BindBody(&cfg); err != nil {
		return e.BadRequestError("Invalid script policy.", nil)
	}
	next, err := compile(cfg)
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if _, exists := (*p.current.Load())[name]; !exists && len(*p.current.Load()) >= maxPolicies {
		return e.BadRequestError("This server supports 32 script policies.", nil)
	}
	raw, _ := json.Marshal(next.Policy)
	if _, err := e.App.DB().NewQuery(`INSERT INTO _nb_script_guard (app,config) VALUES ({:app},{:config}) ON CONFLICT(app) DO UPDATE SET config=excluded.config`).Bind(dbx.Params{"app": name, "config": string(raw)}).Execute(); err != nil {
		return err
	}
	if err := p.load(e.App); err != nil {
		return err
	}
	return p.get(e)
}

func (p *service) remove(e *core.RequestEvent) error {
	name := e.Request.PathValue("app")
	if !appName.MatchString(name) {
		return e.BadRequestError("Use a lowercase app slug.", nil)
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	err := e.App.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().Delete("_nb_script_guard", dbx.HashExp{"app": name}).Execute(); err != nil {
			return err
		}
		_, err := tx.DB().Delete("_nb_script_inventory", dbx.HashExp{"app": name}).Execute()
		return err
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := p.load(e.App); err != nil {
		return err
	}
	p.cacheMu.Lock()
	for k := range p.cache {
		if strings.HasPrefix(k, name+"\x00") {
			delete(p.cache, k)
		}
	}
	p.cacheMu.Unlock()
	return e.NoContent(http.StatusNoContent)
}
