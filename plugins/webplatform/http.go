package webplatform

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/scriptguard"
	"github.com/segz7448/novabase/tools/hook"
)

const adminPath = "/api/novabase/web"
const servePath = "/sites"

var errAttachedDomain = errors.New("detach the site's custom domains before deletion")

var releaseID = regexp.MustCompile(`^[a-f0-9]{64}$`)

type service struct {
	host       string
	domains    *domainService
	uploads    chan struct{}
	transforms chan struct{}
	mu         sync.Mutex
	items      map[string]cacheEntry
	size       int
	epoch      uint64
}

type cacheEntry struct {
	Asset asset
	Until time.Time
}

// Register configures a dedicated content hostname. The hostname is never used
// for Studio or APIs; a blank hostname leaves public serving disabled.
func Register(app core.App, host string) error {
	cfg, err := readDomainConfig(os.Getenv)
	if err != nil {
		return err
	}
	return register(app, host, cfg, net.DefaultResolver)
}

func register(app core.App, host string, cfg domainConfig, resolver dnsResolver) error {
	host = strings.ToLower(strings.TrimSpace(host))
	if host != "" && !acceptableHost(host) {
		return errors.New("NOVABASE_FRONTEND_HOST must be a dedicated DNS hostname without scheme, port or path")
	}
	p := &service{host: host, domains: domainsNew(cfg, host, resolver), uploads: make(chan struct{}, 2), transforms: make(chan struct{}, 2), items: map[string]cacheEntry{}}
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if err := ensure(e.App); err != nil {
			return err
		}
		if err := cfg.validateCertDirectory(e.App.DataDir()); err != nil {
			return err
		}
		if err := ensureDomains(e.App); err != nil {
			return err
		}
		return p.domains.reload(e.App)
	})
	p.domains.registerCron(app)
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.Bind(
			&hook.Handler[*core.RequestEvent]{Priority: -99999, Func: p.isolate},
			&hook.Handler[*core.RequestEvent]{Priority: 9500, Func: p.serveHostedDomain},
		)
		p.domains.bind(e)
		g := e.Router.Group(adminPath).Bind(apis.RequireSuperuserAuth())
		g.GET("", p.list)
		g.POST("", p.configure).Bind(apis.BodyLimit(128 << 10))
		g.GET("/{site}/releases", p.releases)
		g.POST("/{site}/releases", p.upload).Bind(apis.BodyLimit(maxZip))
		g.POST("/{site}/activate", p.activate).Bind(apis.BodyLimit(4096))
		g.DELETE("/{site}/releases/{release}", p.removeRelease)
		g.POST("/{site}/preview", p.preview).Bind(apis.BodyLimit(4096))
		g.POST("/{site}/purge", p.purge)
		g.DELETE("/{site}", p.removeSite)
		route := servePath + "/{site}/{asset...}"
		e.Router.GET(route, p.public)
		e.Router.HEAD(route, p.public)
		return e.Next()
	})
	return nil
}

func (p *service) publicHost(r *http.Request) bool {
	host := r.Host
	if hostname, _, err := net.SplitHostPort(host); err == nil {
		host = hostname
	}
	return p.host != "" && strings.EqualFold(p.host, strings.TrimSuffix(host, "."))
}

func (p *service) isolate(e *core.RequestEvent) error {
	if host, err := authorityHost(e.Request.Host); err == nil {
		if d, known := p.domains.find(host); known {
			if !p.domains.permittedRouting(e, d) {
				return e.NotFoundError("Not found", nil)
			}
			return e.Next()
		}
	}
	if p.publicHost(e.Request) && (!strings.HasPrefix(e.Request.URL.Path, servePath+"/") || (e.Request.Method != http.MethodGet && e.Request.Method != http.MethodHead) || e.Request.PathValue("site") == "" || !validPath(e.Request.URL.Path)) {
		return e.NotFoundError("Not found", nil)
	}
	return e.Next()
}

func (p *service) serveHostedDomain(e *core.RequestEvent) error {
	if handled, err := p.domains.route(e, p); handled {
		return err
	}
	return e.Next()
}

func (p *service) list(e *core.RequestEvent) error {
	result := []site{}
	if err := e.App.DB().NewQuery(`SELECT name,active,config FROM _nb_web_site ORDER BY name`).All(&result); err != nil {
		return err
	}
	for i := range result {
		if err := json.Unmarshal([]byte(result[i].Config), &result[i].Settings); err != nil {
			return err
		}
		if p.host != "" {
			result[i].SiteURL = "https://" + p.host + servePath + "/" + result[i].Name + "/"
		}
	}
	return e.JSON(200, map[string]any{"host": p.host, "sites": result})
}

func badSQL(e *core.RequestEvent, err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Site or release not found", nil)
	}
	if errors.Is(err, errLimit) || errors.Is(err, errActive) || errors.Is(err, errAttachedDomain) {
		return e.BadRequestError(err.Error(), nil)
	}
	return err
}

func (p *service) configure(e *core.RequestEvent) error {
	var form struct {
		Name     string    `json:"name"`
		Settings *Settings `json:"settings"`
	}
	if err := e.BindBody(&form); err != nil || !siteSlug.MatchString(form.Name) || form.Settings == nil {
		return e.BadRequestError("Provide settings and a lowercase site name starting with a letter (then letters, digits or hyphens)", nil)
	}
	if form.Name == "public" {
		return e.BadRequestError("The site name public is reserved for the legacy public directory", nil)
	}
	if err := validate(*form.Settings); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	body, err := json.Marshal(form.Settings)
	if err != nil {
		return err
	}
	err = e.App.RunInTransaction(func(tx core.App) error {
		params := dbx.Params{"name": form.Name, "cfg": string(body)}
		var n int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_web_site WHERE name<>{:name}`).Bind(params).Row(&n); err != nil {
			return err
		}
		if n >= maxSites {
			return errLimit
		}
		_, err := tx.DB().NewQuery(`INSERT INTO _nb_web_site(name,config) VALUES({:name},{:cfg}) ON CONFLICT(name) DO UPDATE SET config=excluded.config`).Bind(params).Execute()
		return err
	})
	if err != nil {
		return badSQL(e, err)
	}
	p.flush(form.Name)
	return e.JSON(200, map[string]any{"name": form.Name, "settings": form.Settings})
}

func (p *service) releases(e *core.RequestEvent) error {
	s, err := loadSite(e.App, e.Request.PathValue("site"))
	if err != nil {
		return badSQL(e, err)
	}
	out := []release{}
	if err := e.App.DB().NewQuery(`SELECT id,label,created,count,size FROM _nb_web_release WHERE site={:site} ORDER BY created DESC,id`).Bind(dbx.Params{"site": s.Name}).All(&out); err != nil {
		return err
	}
	return e.JSON(200, map[string]any{"site": s, "releases": out})
}

func (p *service) upload(e *core.RequestEvent) error {
	select {
	case p.uploads <- struct{}{}:
		defer func() { <-p.uploads }()
	default:
		return e.Error(429, "Too many simultaneous uploads", nil)
	}
	label := strings.TrimSpace(e.Request.Header.Get("X-Nova-Release-Label"))
	if len(label) > 120 {
		return e.BadRequestError("Release label exceeds 120 bytes", nil)
	}
	b, err := io.ReadAll(io.LimitReader(e.Request.Body, maxZip+1))
	if err != nil || len(b) > maxZip {
		return e.BadRequestError("Upload ZIP is bigger than 16 MiB or unreadable", nil)
	}
	r, err := staging(e.App, e.Request.PathValue("site"), label, b)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errLimit) {
		return badSQL(e, err)
	}
	if err != nil {
		return e.BadRequestError("Could not stage ZIP", err)
	}
	return e.JSON(201, r)
}

func (p *service) activate(e *core.RequestEvent) error {
	var form struct {
		Release *string `json:"release"`
	}
	if err := e.BindBody(&form); err != nil || form.Release == nil || (*form.Release != "" && !releaseID.MatchString(*form.Release)) {
		return e.BadRequestError("Provide a release ID or an empty ID to unpublish", nil)
	}
	name := e.Request.PathValue("site")
	res, err := e.App.DB().NewQuery(`UPDATE _nb_web_site SET active={:id} WHERE name={:site} AND ({:id}='' OR EXISTS(SELECT 1 FROM _nb_web_release WHERE site={:site} AND id={:id}))`).Bind(dbx.Params{"site": name, "id": form.Release}).Execute()
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return badSQL(e, sql.ErrNoRows)
	}
	p.flush(name)
	return e.JSON(200, map[string]any{"active": *form.Release})
}

func (p *service) removeRelease(e *core.RequestEvent) error {
	name, id := e.Request.PathValue("site"), e.Request.PathValue("release")
	err := e.App.RunInTransaction(func(tx core.App) error {
		s, err := loadSite(tx, name)
		if err != nil {
			return err
		}
		if s.Active == id {
			return errActive
		}
		_, err = tx.DB().NewQuery(`DELETE FROM _nb_web_asset WHERE site={:site} AND id={:id}`).Bind(dbx.Params{"site": name, "id": id}).Execute()
		if err != nil {
			return err
		}
		r, err := tx.DB().NewQuery(`DELETE FROM _nb_web_release WHERE site={:site} AND id={:id}`).Bind(dbx.Params{"site": name, "id": id}).Execute()
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err == nil && n != 1 {
			return sql.ErrNoRows
		}
		return err
	})
	if err != nil {
		return badSQL(e, err)
	}
	p.flush(name)
	return e.NoContent(204)
}

func (p *service) removeSite(e *core.RequestEvent) error {
	name := e.Request.PathValue("site")
	err := e.App.RunInTransaction(func(tx core.App) error {
		s, err := loadSite(tx, name)
		if err != nil {
			return err
		}
		if s.Active != "" {
			return errActive
		}
		var domains int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_web_domain WHERE site={:site} AND removed=0`).Bind(dbx.Params{"site": name}).Row(&domains); err != nil {
			return err
		}
		if domains > 0 {
			return errAttachedDomain
		}
		for _, table := range []string{"_nb_web_asset", "_nb_web_release", "_nb_web_site"} {
			col := "site"
			if table == "_nb_web_site" {
				col = "name"
			}
			if _, err := tx.DB().NewQuery("DELETE FROM " + table + " WHERE " + col + "={:site}").Bind(dbx.Params{"site": name}).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return badSQL(e, err)
	}
	p.flush(name)
	return e.NoContent(204)
}

func (p *service) preview(e *core.RequestEvent) error {
	var form struct {
		Path string `json:"path"`
	}
	if err := e.BindBody(&form); err != nil || !validPath(form.Path) {
		return e.BadRequestError("Use a local path starting with /", nil)
	}
	v, err := EvaluatePath(e.App, e.Request.PathValue("site"), form.Path, nil)
	if err != nil {
		return badSQL(e, err)
	}
	return e.JSON(200, v)
}

func (p *service) purge(e *core.RequestEvent) error {
	name := e.Request.PathValue("site")
	if _, err := loadSite(e.App, name); err != nil {
		return badSQL(e, err)
	}
	return e.JSON(200, map[string]any{"purged": p.flush(name)})
}

func (p *service) flush(name string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.epoch++
	count := 0
	for key, a := range p.items {
		if strings.HasPrefix(key, name+"\x00") {
			p.size -= len(a.Asset.Data)
			delete(p.items, key)
			count++
		}
	}
	return count
}

func (p *service) lookup(key string) (asset, uint64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	hit, ok := p.items[key]
	if ok && time.Now().Before(hit.Until) {
		return hit.Asset, p.epoch, true
	}
	if ok {
		p.size -= len(hit.Asset.Data)
		delete(p.items, key)
	}
	return asset{}, p.epoch, false
}

func (p *service) cache(key string, a asset, ttl int, epoch uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if epoch != p.epoch {
		return
	}
	if old, ok := p.items[key]; ok {
		p.size -= len(old.Asset.Data)
		delete(p.items, key)
	}
	for p.size+len(a.Data) > 32<<20 || len(p.items) >= 512 {
		for k, v := range p.items {
			p.size -= len(v.Asset.Data)
			delete(p.items, k)
			break
		}
	}
	p.items[key] = cacheEntry{a, time.Now().Add(time.Duration(ttl) * time.Second)}
	p.size += len(a.Data)
}

func getAsset(app core.App, name, id, filename string) (asset, error) {
	a := asset{}
	err := app.DB().NewQuery(`SELECT bytes,digest FROM _nb_web_asset WHERE site={:site} AND id={:id} AND filename={:filename}`).Bind(dbx.Params{"site": name, "id": id, "filename": strings.ToLower(filename)}).Row(&a.Data, &a.Digest)
	ext := strings.ToLower(path.Ext(filename))
	switch ext {
	case ".html", ".htm":
		a.ContentType = "text/html; charset=utf-8"
	case ".js", ".mjs":
		a.ContentType = "text/javascript; charset=utf-8"
	case ".css":
		a.ContentType = "text/css; charset=utf-8"
	case ".json", ".map", ".webmanifest":
		a.ContentType = "application/json"
	case ".svg":
		a.ContentType = "image/svg+xml"
	case ".png", ".webp", ".avif":
		a.ContentType = "image/" + ext[1:]
	case ".jpg", ".jpeg":
		a.ContentType = "image/jpeg"
	case ".wasm":
		a.ContentType = "application/wasm"
	case ".woff", ".woff2":
		a.ContentType = "font/" + ext[1:]
	default:
		a.ContentType = mime.TypeByExtension(ext)
	}
	if a.ContentType == "" {
		a.ContentType = "application/octet-stream"
	}
	return a, err
}

func (p *service) public(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	if !p.publicHost(e.Request) {
		return e.NotFoundError("Not found", nil)
	}
	name, file := e.Request.PathValue("site"), e.Request.PathValue("asset")
	return p.serveSite(e, name, file, servePath+"/"+name)
}

func (p *service) serveSite(e *core.RequestEvent, name, file, mount string) error {
	if !siteSlug.MatchString(name) || !validPath("/"+file) {
		return e.NotFoundError("Not found", nil)
	}
	s, err := loadSite(e.App, name)
	if err != nil || s.Active == "" {
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return e.NotFoundError("Unpublished site", nil)
	}
	requested := "/" + file
	query := e.Request.URL.Query()
	rules := evaluate(s.Settings, requested, query)
	if rules.RedirectCode != 0 {
		http.Redirect(e.Response, e.Request, mount+rules.RedirectTo, rules.RedirectCode)
		return nil
	}
	if file == "" || strings.HasSuffix(file, "/") {
		file += "index.html"
	}
	var preset *ImagePreset
	format := ""
	variant := query.Get("variant")
	if variant != "" {
		for _, spec := range s.Settings.Images {
			if spec.Name == variant {
				preset = &spec
				format = spec.Format
				break
			}
		}
		if preset == nil || len(query) != 1 || len(query["variant"]) != 1 {
			return e.NotFoundError("Unknown image preset", nil)
		}
		if format == "auto" {
			format = "jpeg"
			if acceptsWebP(e.Request.Header.Get("Accept")) {
				format = "webp"
			}
			e.Response.Header().Set("Vary", "Accept")
		}
	}
	rev := sha256.Sum256([]byte(s.Config))
	identity := strings.Join([]string{name, s.Active, hex.EncodeToString(rev[:]), requested, variant, format}, "\x00")
	duration := rules.CacheTTL
	allowed := cacheScope(e.Request)
	if preset != nil && e.Request.Header.Get("Cookie") == "" && e.Request.Header.Get("Authorization") == "" && e.Request.Header.Get("X-Api-Key") == "" {
		allowed = true
	}
	if apis.IsSharedResponseCacheDisabled(e.Request) || !allowed || strings.Contains(e.Request.Header.Get("Cache-Control"), "no-cache") || strings.Contains(e.Request.Header.Get("Cache-Control"), "no-store") {
		duration = 0
	}
	a, epoch, hit := p.lookup(identity)
	if !hit || duration == 0 {
		a, err = getAsset(e.App, name, s.Active, file)
		if errors.Is(err, sql.ErrNoRows) && s.Settings.SPA && preset == nil && !strings.Contains(path.Base(file), ".") && strings.Contains(e.Request.Header.Get("Accept"), "text/html") {
			file = "index.html"
			a, err = getAsset(e.App, name, s.Active, file)
			duration = 0
		}
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) && preset == nil {
				return p.notFound(e, s)
			}
			return badSQL(e, err)
		}
		if preset != nil {
			select {
			case p.transforms <- struct{}{}:
				defer func() { <-p.transforms }()
			default:
				return e.Error(429, "Image processor busy", nil)
			}
			a, err = transform(a, *preset, format)
			if err != nil {
				return e.BadRequestError("Unsupported or oversized image", nil)
			}
		}
		if duration > 0 {
			p.cache(identity, a, duration, epoch)
		}
	}
	protected := false
	if strings.HasPrefix(a.ContentType, "text/html") {
		a.Data, protected = scriptguard.Apply(e, name, file, a.Data)
	}
	if protected {
		duration = 0
	}
	header := e.Response.Header()
	if duration > 0 {
		header.Set("Cache-Control", "public, max-age=0, must-revalidate")
		if hit {
			header.Set("X-Nova-Cache", "HIT")
		} else {
			header.Set("X-Nova-Cache", "MISS")
		}
	} else {
		header.Set("X-Nova-Cache", "BYPASS")
	}
	header.Set("Content-Type", a.ContentType)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Cross-Origin-Opener-Policy", "same-origin")
	header.Set("X-Frame-Options", "DENY")
	if !protected {
		sum := sha256.Sum256([]byte(s.Active + "\x00" + a.Digest))
		header.Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
	}
	http.ServeContent(e.Response, e.Request, file, time.Time{}, bytes.NewReader(a.Data))
	return nil
}

// notFound serves a branded error asset from the same active release. It
// cannot redirect or cause the missing path to become a successful response.
func (p *service) notFound(e *core.RequestEvent, s site) error {
	if s.Settings.NotFoundPage == "" {
		return e.NotFoundError("Asset not found", nil)
	}
	file := strings.TrimPrefix(s.Settings.NotFoundPage, "/")
	a, err := getAsset(e.App, s.Name, s.Active, file)
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Asset not found", nil)
	}
	if err != nil {
		return err
	}
	formatted, _ := scriptguard.Apply(e, s.Name, file, a.Data)
	h := e.Response.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("X-Nova-Cache", "BYPASS")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Length", strconv.Itoa(len(formatted)))
	h.Del("ETag")
	e.Response.WriteHeader(http.StatusNotFound)
	if e.Request.Method == http.MethodHead {
		return nil
	}
	_, err = e.Response.Write(formatted)
	return err
}
