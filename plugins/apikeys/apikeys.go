// Package apikeys adds per-client API keys with rate limiting.
//
// Superusers manage keys through /api/novabase/keys. Clients send a key in the
// X-API-Key header (or "Authorization: ApiKey <key>"). Each key has its own
// request budget per time window; going over it returns 429 with Retry-After.
// With Config.Require set, every /api/ request except health checks and the
// superuser/admin endpoints must carry a valid key.
package apikeys

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/agentpolicy"
	"github.com/segz7448/novabase/tools/hook"
)

const (
	CollectionName = "_nb_api_keys"
	KeyPrefix      = "nbk_"
	Header         = "X-API-Key"
	// ContextKey holds the validated key record on the request event.
	ContextKey = "novabaseApiKey"

	DefaultLimit  = 60
	DefaultWindow = 60 // seconds
)

// Config holds the plugin options.
type Config struct {
	// Require makes a valid key mandatory for /api/ requests.
	Require bool
}

type window struct {
	start time.Time
	count int
}

type plugin struct {
	app    core.App
	config Config

	mu       sync.Mutex
	windows  map[string]*window
	lastSeen map[string]time.Time
}

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App, config Config) {
	if err := Register(app, config); err != nil {
		panic(err)
	}
}

// Register registers the API keys plugin.
func Register(app core.App, config Config) error {
	p := &plugin{app: app, config: config, windows: map[string]*window{}, lastSeen: map[string]time.Time{}}

	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return p.ensureCollection()
	})

	app.OnServe().Bind(&hook.Handler[*core.ServeEvent]{
		Func: func(e *core.ServeEvent) error {
			e.Router.Bind(&hook.Handler[*core.RequestEvent]{
				Id:       "novabaseApiKeys",
				Priority: -1000,
				Func:     p.middleware,
			})

			g := e.Router.Group("/api/novabase/keys").Bind(apis.RequireSuperuserAuth())
			g.GET("", p.list)
			g.POST("", p.create)
			g.DELETE("/{id}", p.remove)
			return e.Next()
		},
	})
	return nil
}

func (p *plugin) ensureCollection() error {
	if c, err := p.app.FindCollectionByNameOrId(CollectionName); err == nil {
		// add the scope fields to collections created by earlier versions
		changed := false
		if c.Fields.GetByName("scopes") == nil {
			c.Fields.Add(&core.TextField{Name: "scopes"}, &core.TextField{Name: "collections"})
			changed = true
		}
		if c.Fields.GetByName("policy") == nil {
			c.Fields.Add(&core.JSONField{Name: "policy", MaxSize: 64 << 10})
			changed = true
		}
		if changed {
			return p.app.Save(c)
		}
		return nil
	}
	c := core.NewBaseCollection(CollectionName)
	c.System = true
	c.Fields.Add(
		&core.TextField{Name: "name", Required: true},
		&core.TextField{Name: "prefix"},
		&core.TextField{Name: "key_hash", Required: true, Hidden: true},
		&core.NumberField{Name: "rate_limit", Min: ptr(1.0), OnlyInt: true},
		&core.NumberField{Name: "window_seconds", Min: ptr(1.0), OnlyInt: true},
		&core.BoolField{Name: "enabled"},
		&core.TextField{Name: "scopes"},
		&core.TextField{Name: "collections"},
		&core.JSONField{Name: "policy", MaxSize: 64 << 10},
		&core.DateField{Name: "last_used"},
		&core.AutodateField{Name: "created", OnCreate: true},
	)
	c.AddIndex("idx_nb_api_keys_hash", true, "key_hash", "")
	return p.app.Save(c)
}

func ptr[T any](v T) *T { return &v }

func hashKey(k string) string {
	h := sha256.Sum256([]byte(k))
	return hex.EncodeToString(h[:])
}

func extractKey(r *http.Request) string {
	if k := strings.TrimSpace(r.Header.Get(Header)); k != "" {
		return k
	}
	if a := r.Header.Get("Authorization"); len(a) > 7 && strings.EqualFold(a[:7], "ApiKey ") {
		return strings.TrimSpace(a[7:])
	}
	return ""
}

func exempt(path string) bool {
	return path == "/api/health" ||
		// superuser management endpoints; data endpoints such as fn, search,
		// vector, broadcast and mcp follow the normal key rules
		strings.HasPrefix(path, "/api/novabase/keys") ||
		strings.HasPrefix(path, "/api/novabase/queues") ||
		strings.HasPrefix(path, "/api/novabase/jobs/") ||
		strings.HasPrefix(path, "/api/novabase/functions") ||
		strings.HasPrefix(path, "/api/collections/_superusers/") ||
		strings.HasPrefix(path, "/_/")
}

func (p *plugin) middleware(e *core.RequestEvent) error {
	path := e.Request.URL.Path
	if !strings.HasPrefix(path, "/api/") || exempt(path) {
		return e.Next()
	}

	key := extractKey(e.Request)
	if key == "" {
		if p.config.Require {
			return e.UnauthorizedError("An API key is required (X-API-Key header).", nil)
		}
		return e.Next()
	}

	rec, err := p.app.FindFirstRecordByData(CollectionName, "key_hash", hashKey(key))
	if err != nil || !rec.GetBool("enabled") {
		return e.UnauthorizedError("Invalid or disabled API key.", nil)
	}

	limit := rec.GetInt("rate_limit")
	if limit <= 0 {
		limit = DefaultLimit
	}
	win := time.Duration(rec.GetInt("window_seconds")) * time.Second
	if win <= 0 {
		win = DefaultWindow * time.Second
	}

	allowed, remaining, reset := p.take(rec.Id, limit, win)
	h := e.Response.Header()
	h.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	h.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
	h.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
	if !allowed {
		retry := int(time.Until(reset).Seconds()) + 1
		h.Set("Retry-After", strconv.Itoa(retry))
		return e.TooManyRequestsError("API key rate limit exceeded.", nil)
	}

	p.touch(rec)
	e.Set(ContextKey, rec)
	return e.Next()
}

// take consumes one request from the key's budget.
func (p *plugin) take(id string, limit int, win time.Duration) (ok bool, remaining int, reset time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	w := p.windows[id]
	if w == nil || now.Sub(w.start) >= win {
		w = &window{start: now}
		p.windows[id] = w
	}
	reset = w.start.Add(win)
	if w.count >= limit {
		return false, 0, reset
	}
	w.count++
	return true, limit - w.count, reset
}

// touch records last_used at most once a minute per key.
func (p *plugin) touch(rec *core.Record) {
	p.mu.Lock()
	last := p.lastSeen[rec.Id]
	if time.Since(last) < time.Minute {
		p.mu.Unlock()
		return
	}
	p.lastSeen[rec.Id] = time.Now()
	p.mu.Unlock()

	go func() {
		fresh, err := p.app.FindRecordById(CollectionName, rec.Id)
		if err != nil {
			return
		}
		fresh.Set("last_used", time.Now().UTC())
		_ = p.app.Save(fresh)
	}()
}

func (p *plugin) list(e *core.RequestEvent) error {
	recs, err := e.App.FindAllRecords(CollectionName)
	if err != nil {
		return e.InternalServerError("", err)
	}
	items := make([]map[string]any, 0, len(recs))
	for _, r := range recs {
		items = append(items, view(r))
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func view(r *core.Record) map[string]any {
	return map[string]any{
		"id":             r.Id,
		"name":           r.GetString("name"),
		"prefix":         r.GetString("prefix"),
		"rate_limit":     r.GetInt("rate_limit"),
		"window_seconds": r.GetInt("window_seconds"),
		"enabled":        r.GetBool("enabled"),
		"scopes":         r.GetString("scopes"),
		"collections":    r.GetString("collections"),
		"policy":         json.RawMessage(policyRaw(r)),
		"last_used":      r.GetString("last_used"),
		"created":        r.GetString("created"),
	}
}

func (p *plugin) create(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var body struct {
		Name          string `json:"name"`
		RateLimit     int    `json:"rate_limit"`
		WindowSeconds int    `json:"window_seconds"`
		// Scopes is a comma separated list, for example "mcp:read,mcp:write".
		Scopes string `json:"scopes"`
		// Collections limits which collections MCP can touch (comma separated, required for MCP).
		Collections string `json:"collections"`
		// Policy limits MCP tool calls, see plugins/agentpolicy.
		Policy json.RawMessage `json:"policy"`
	}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid body.", err)
	}
	if strings.TrimSpace(body.Name) == "" {
		return e.BadRequestError("name is required.", nil)
	}
	scopes := split(body.Scopes)
	if slices.Contains(scopes, "mcp:read") || slices.Contains(scopes, "mcp:write") {
		if !slices.Contains(scopes, "mcp:read") || len(split(body.Collections)) == 0 {
			return e.BadRequestError("MCP requires mcp:read and an explicit collection allowlist.", nil)
		}
		names := []string{}
		for _, name := range split(body.Collections) {
			col, err := e.App.FindCollectionByNameOrId(name)
			if err != nil || col.System || strings.HasPrefix(col.Name, "_") {
				return e.BadRequestError("MCP allowlist entries must be existing user collections.", nil)
			}
			if !slices.Contains(names, col.Name) {
				names = append(names, col.Name)
			}
		}
		body.Collections = strings.Join(names, ",")
	}

	if body.RateLimit <= 0 {
		body.RateLimit = DefaultLimit
	}
	if body.WindowSeconds <= 0 {
		body.WindowSeconds = DefaultWindow
	}

	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return e.InternalServerError("", err)
	}
	key := KeyPrefix + hex.EncodeToString(raw)

	col, err := e.App.FindCachedCollectionByNameOrId(CollectionName)
	if err != nil {
		return e.InternalServerError("", err)
	}
	rec := core.NewRecord(col)
	rec.Set("name", body.Name)
	rec.Set("prefix", key[:len(KeyPrefix)+6])
	rec.Set("key_hash", hashKey(key))
	rec.Set("rate_limit", body.RateLimit)
	rec.Set("window_seconds", body.WindowSeconds)
	rec.Set("enabled", true)
	rec.Set("scopes", strings.TrimSpace(body.Scopes))
	rec.Set("collections", strings.TrimSpace(body.Collections))
	if len(body.Policy) > 0 {
		if _, err := agentpolicy.Parse(string(body.Policy)); err != nil {
			return e.BadRequestError("Invalid policy: "+err.Error(), nil)
		}
		rec.Set("policy", string(body.Policy))
	}
	if err := e.App.Save(rec); err != nil {
		return e.BadRequestError("Failed to create key.", err)
	}

	out := view(rec)
	out["key"] = key // shown once, only the hash is stored
	return e.JSON(http.StatusOK, out)
}

func (p *plugin) remove(e *core.RequestEvent) error {
	rec, err := e.App.FindRecordById(CollectionName, e.Request.PathValue("id"))
	if err != nil {
		return e.NotFoundError("", err)
	}
	if err := e.App.Delete(rec); err != nil {
		return e.InternalServerError("", err)
	}
	return e.NoContent(http.StatusNoContent)
}

// Key describes the API key a request was made with.
type Key struct {
	ID          string
	Name        string
	Scopes      []string
	Collections []string // empty means all user collections
	Policy      string   // raw JSON policy, see plugins/agentpolicy
}

func split(v string) []string {
	var out []string
	for _, x := range strings.Split(v, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// FromRecord converts a key record.
func FromRecord(r *core.Record) *Key {
	return &Key{ID: r.Id, Name: r.GetString("name"), Scopes: split(r.GetString("scopes")), Collections: split(r.GetString("collections")), Policy: policyRaw(r)}
}

// FromRequest returns the key the request carried, or nil.
func FromRequest(e *core.RequestEvent) *Key {
	if r, ok := e.Get(ContextKey).(*core.Record); ok && r != nil {
		return FromRecord(r)
	}
	return nil
}

// Lookup validates a raw key outside of a request (for example the MCP stdio mode).
func Lookup(app core.App, raw string) (*Key, error) {
	rec, err := app.FindFirstRecordByData(CollectionName, "key_hash", hashKey(raw))
	if err != nil || !rec.GetBool("enabled") {
		return nil, http.ErrNoCookie
	}
	return FromRecord(rec), nil
}

// Has reports whether the key carries the scope.
func (k *Key) Has(scope string) bool {
	for _, s := range k.Scopes {
		if s == scope || s == "*" {
			return true
		}
	}
	return false
}

// CanCollection reports whether the key may touch the collection.
func (k *Key) CanCollection(name string) bool {
	if len(k.Collections) == 0 {
		return true
	}
	for _, c := range k.Collections {
		if c == name {
			return true
		}
	}
	return false
}

func policyRaw(r *core.Record) string {
	p := strings.TrimSpace(r.GetString("policy"))
	if p == "" {
		return "null"
	}
	return p
}
