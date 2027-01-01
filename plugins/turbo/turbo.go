// Package turbo is the Turbo Engine X100: NovaBase performance layer.
//
// Response cache: GET requests for records of user collections
// (/api/collections/{name}/records and /records/{id}) are answered from memory
// when an identical request was answered before. A cached answer is valid only
// while
//
//   - no record or collection anywhere has been created, changed or deleted
//     since it was stored (one global generation counter, so rules that look at
//     other collections can never serve stale data), and
//   - it is younger than the TTL (default 2s, NB_CACHE_TTL=0 turns the cache
//     off, NB_CACHE_TTL=500ms or 5s changes it), which bounds staleness for time
//     based rules and for writes made outside this process.
//
// The cache key holds the path, the whole query string, the authenticated
// identity (or anonymous), the API key and Accept-Encoding, so one user never
// sees an answer computed for another. Internal collections (names starting
// with "_") are never cached. Rate limits, API key checks and the activity log
// still run on cache hits. Responses carry X-NovaBase-Cache: hit or miss.
//
// GC: the Go garbage collector is set to run less often (GOGC 200 unless the
// GOGC or NB_GOGC environment variable is set), trading a little memory for
// less CPU.
package turbo

import (
	"net/http"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
)

const (
	maxEntryBytes = 2 << 20
	maxTotalBytes = 64 << 20
)

type entry struct {
	status  int
	header  http.Header
	body    []byte
	gen     uint64
	expires time.Time
}

type cache struct {
	ttl   time.Duration
	gen   atomic.Uint64
	mu    sync.RWMutex
	m     map[string]*entry
	bytes int
	hits  atomic.Uint64
	miss  atomic.Uint64
	fill  [256]sync.Mutex
}

// Stats is exposed for tests and the stats endpoint.
type Stats struct {
	Hits, Misses uint64
	Entries      int
	Bytes        int
}

var global atomic.Pointer[cache]

// CacheStats returns the response cache counters.
func CacheStats() Stats {
	c := global.Load()
	if c == nil {
		return Stats{}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return Stats{Hits: c.hits.Load(), Misses: c.miss.Load(), Entries: len(c.m), Bytes: c.bytes}
}

// MustRegister registers the plugin.
func fnv32(s string) uint32 {
	h := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		h = (h ^ uint32(s[i])) * 16777619
	}
	return h
}

func MustRegister(app core.App) {
	// Turbo Engine X100 write path: checkpoints leave the write path. Writers no
	// longer pause to copy the WAL; a background loop runs PASSIVE checkpoints
	// (never blocks writers) and a TRUNCATE one when the WAL is large and idle.
	// durability is unchanged: WAL + synchronous=NORMAL stay as they were.
	// NB_WAL_BG=0 restores the SQLite default.
	if core.Quiet(app) == nil && os.Getenv("NB_WAL_BG") != "0" && strings.TrimSpace(os.Getenv("NOVABASE_PITR_DIR")) == "" {
		core.WALAutoCheckpoint = 0
		app.OnServe().BindFunc(func(e *core.ServeEvent) error {
			go walLoop(e.App)
			return e.Next()
		})
	}

	// soft heap limit so a connection flood makes the GC work harder instead of
	// letting the process grow until the OS kills it (NB_MEMLIMIT_MB, default 1024, 0 = off)
	if os.Getenv("GOMEMLIMIT") == "" {
		mb := 1024
		if v, err := strconv.Atoi(os.Getenv("NB_MEMLIMIT_MB")); err == nil {
			mb = v
		}
		if mb > 0 {
			debug.SetMemoryLimit(int64(mb) << 20)
		}
	}
	if os.Getenv("GOGC") == "" {
		pct := 200
		if v, err := strconv.Atoi(os.Getenv("NB_GOGC")); err == nil && v > 0 {
			pct = v
		}
		debug.SetGCPercent(pct)
	}

	ttl := 2 * time.Second
	if v := os.Getenv("NB_CACHE_TTL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			ttl = d
		} else if n, err := strconv.Atoi(v); err == nil {
			ttl = time.Duration(n) * time.Second
		}
	}
	if ttl <= 0 {
		return
	}
	c := &cache{ttl: ttl, m: map[string]*entry{}}
	global.Store(c)

	bump := func(e interface{ Next() error }) error { c.gen.Add(1); return e.Next() }
	for _, h := range []*hook.TaggedHook[*core.RecordEvent]{app.OnRecordAfterCreateSuccess(), app.OnRecordAfterUpdateSuccess(), app.OnRecordAfterDeleteSuccess()} {
		h.Bind(&hook.Handler[*core.RecordEvent]{Priority: -9000, Func: func(e *core.RecordEvent) error { return bump(e) }})
	}
	for _, h := range []*hook.TaggedHook[*core.CollectionEvent]{app.OnCollectionAfterCreateSuccess(), app.OnCollectionAfterUpdateSuccess(), app.OnCollectionAfterDeleteSuccess()} {
		h.Bind(&hook.Handler[*core.CollectionEvent]{Priority: -9000, Func: func(e *core.CollectionEvent) error { return bump(e) }})
	}
	// also bump before the change is visible to other readers
	for _, h := range []*hook.TaggedHook[*core.RecordEvent]{app.OnRecordCreateExecute(), app.OnRecordUpdateExecute(), app.OnRecordDeleteExecute()} {
		h.Bind(&hook.Handler[*core.RecordEvent]{Priority: -9000, Func: func(e *core.RecordEvent) error { return bump(e) }})
	}

	app.OnServe().Bind(&hook.Handler[*core.ServeEvent]{
		Func: func(e *core.ServeEvent) error {
			// last of the global middlewares, so a hit never skips one that an
			// app added to check or reject requests
			e.Router.Bind(&hook.Handler[*core.RequestEvent]{Id: "novabaseTurboCache", Priority: 1 << 30, Func: c.middleware})
			return e.Next()
		},
	})
}

func cacheable(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	p := r.URL.Path
	const pre = "/api/collections/"
	if !strings.HasPrefix(p, pre) {
		return false
	}
	rest := p[len(pre):]
	name, tail, ok := strings.Cut(rest, "/")
	if !ok || name == "" || name[0] == '_' || !strings.HasPrefix(tail, "records") {
		return false
	}
	tail = tail[len("records"):]
	if tail != "" && (tail[0] != '/' || strings.Contains(tail[1:], "/")) {
		return false // auth-*, request-*, files and other sub routes
	}
	return true
}

func (c *cache) key(e *core.RequestEvent) string {
	authCollection, authId, apiKey := "", "", ""
	if e.Auth != nil {
		authCollection, authId = e.Auth.Collection().Id, e.Auth.Id
	}
	if k, ok := e.Get("novabaseApiKey").(*core.Record); ok && k != nil {
		apiKey = k.Id
	}
	// each part is length prefixed, so no value can pass for its neighbour
	var b strings.Builder
	for _, part := range [...]string{e.Request.URL.Path, e.Request.URL.RawQuery, authCollection, authId, apiKey,
		e.Request.Header.Get("Accept-Encoding"), e.Request.Header.Get("Origin")} {
		b.WriteString(strconv.Itoa(len(part)))
		b.WriteByte(':')
		b.WriteString(part)
	}
	return b.String()
}

type recorder struct {
	http.ResponseWriter
	status int
	body   []byte
	over   bool
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if !r.over {
		if len(r.body)+len(p) > maxEntryBytes {
			r.over = true
			r.body = nil
		} else {
			r.body = append(r.body, p...)
		}
	}
	return r.ResponseWriter.Write(p)
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (c *cache) middleware(e *core.RequestEvent) error {
	if apis.IsSharedResponseCacheDisabled(e.Request) || !cacheable(e.Request) || e.Request.Header.Get("Cache-Control") == "no-cache" || e.Request.Header.Get("Cache-Control") == "no-store" {
		return e.Next()
	}
	collection, action, ok := sharable(e)
	if !ok {
		return e.Next()
	}
	key := c.key(e)
	gen := c.gen.Load()

	c.mu.RLock()
	en := c.m[key]
	c.mu.RUnlock()
	if en != nil && en.gen == gen && time.Now().Before(en.expires) {
		// the handler is skipped, its rate limit must not be
		if err := apis.CheckRecordReadRateLimit(e, collection, action); err != nil {
			return err
		}
		c.hits.Add(1)
		h := e.Response.Header()
		for k, v := range en.header {
			h[k] = v
		}
		h.Set("X-NovaBase-Cache", "hit")
		e.Response.WriteHeader(en.status)
		_, err := e.Response.Write(en.body)
		return err
	}

	// Turbo Engine X100 miss coalescing: concurrent identical misses queue behind
	// one filler instead of all hitting the database at once (cache stampede).
	fl := &c.fill[fnv32(key)%uint32(len(c.fill))]
	fl.Lock()
	defer fl.Unlock()
	c.mu.RLock()
	en = c.m[key]
	c.mu.RUnlock()
	if en != nil && en.gen == c.gen.Load() && time.Now().Before(en.expires) {
		// the handler is skipped, its rate limit must not be
		if err := apis.CheckRecordReadRateLimit(e, collection, action); err != nil {
			return err
		}
		c.hits.Add(1)
		h := e.Response.Header()
		for k, v := range en.header {
			h[k] = v
		}
		h.Set("X-NovaBase-Cache", "hit")
		e.Response.WriteHeader(en.status)
		_, err := e.Response.Write(en.body)
		return err
	}

	c.miss.Add(1)
	rec := &recorder{ResponseWriter: e.Response}
	e.Response = rec
	e.Response.Header().Set("X-NovaBase-Cache", "miss")
	err := e.Next()
	e.Response = rec.ResponseWriter
	if err == nil && rec.status == http.StatusOK && !rec.over && len(rec.body) > 0 && c.gen.Load() == gen {
		hdr := http.Header{}
		for k, v := range rec.ResponseWriter.Header() {
			switch k {
			case "Content-Type", "Content-Encoding", "Vary", "Content-Length", "Cache-Control", "Etag":
				hdr[k] = append([]string(nil), v...)
			}
		}
		body := rec.body
		c.mu.Lock()
		if c.bytes+len(body) > maxTotalBytes || len(c.m) > 4000 {
			c.m = map[string]*entry{}
			c.bytes = 0
		}
		if old := c.m[key]; old != nil {
			c.bytes -= len(old.body)
		}
		c.m[key] = &entry{status: rec.status, header: hdr, body: body, gen: gen, expires: time.Now().Add(c.ttl)}
		c.bytes += len(body)
		c.mu.Unlock()
	}
	return err
}

func walLoop(app core.App) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	// never take the process down: the DB handle is nil while the app shuts down
	defer func() { _ = recover() }()
	for range t.C {
		db := app.DB()
		if db == nil {
			return
		}
		var busy, logPages, ckPages int
		if err := db.NewQuery("PRAGMA wal_checkpoint(PASSIVE)").Row(&busy, &logPages, &ckPages); err != nil {
			continue
		}
		// everything checkpointed and the log is big: reset it so the file shrinks
		if logPages > 20000 && logPages == ckPages {
			_, _ = db.NewQuery("PRAGMA wal_checkpoint(RESTART)").Execute()
		}
	}
}
