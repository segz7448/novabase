// Package hub is the NovaBase Plugin Hub: install NovaFunctions from a JSON
// catalog, with a hash check and a superuser confirmation.
//
// The catalog is any JSON file reachable over http(s), set with the
// NB_HUB_CATALOG environment variable (the host picks the catalog, callers
// cannot point it elsewhere):
//
//	{"plugins":[{"name":"slugify","version":"1.2.0","description":"...",
//	             "type":"function","url":"slugify.js","sha256":"<hex>","license":"MIT"}]}
//
// "url" may be relative to the catalog URL. Only type "function" is supported:
// the file is stored as <functions dir>/<name>.js, where NovaFunctions picks it
// up without a restart.
//
// All endpoints are superuser only:
//
//	GET    /api/novabase/hub/catalog            catalog with installed version and update_available
//	POST   /api/novabase/hub/install            {"name":"slugify"}  returns a preview, installs nothing
//	POST   /api/novabase/hub/install            {"name":"slugify","confirm_sha256":"<hex>"}  installs
//	DELETE /api/novabase/hub/installed/{name}   removes the file and the record
//
// The confirmation must echo the hash the catalog lists, which the preview
// showed together with the source code. The download is hashed and rejected
// when it differs, and the installed file is never written otherwise. A catalog
// entry cannot overwrite a function that was not installed through the Hub.
package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

const InstalledCollection = "_nb_hub_installed"

var nameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// Config is the plugin configuration.
type Config struct {
	// FunctionsDir returns the folder NovaFunctions reads (default pb_functions next to the data dir).
	FunctionsDir func() string
	// CatalogURL overrides the NB_HUB_CATALOG environment variable.
	CatalogURL string
}

type entry struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	Type        string `json:"type"`
	URL         string `json:"url"`
	SHA256      string `json:"sha256"`
	License     string `json:"license"`
}

type plugin struct {
	app    core.App
	cfg    Config
	client *http.Client
}

// MustRegister registers the plugin.
func MustRegister(app core.App, cfg Config) {
	p := &plugin{app: app, cfg: cfg, client: &http.Client{Timeout: 30 * time.Second}}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if err := p.ensure(); err != nil {
			return err
		}
		g := e.Router.Group("/api/novabase/hub")
		g.Bind(apis.RequireSuperuserAuth())
		g.GET("/catalog", p.catalog)
		g.POST("/install", p.install)
		g.DELETE("/installed/{name}", p.remove)
		return e.Next()
	})
}

func (p *plugin) ensure() error {
	if _, err := p.app.FindCollectionByNameOrId(InstalledCollection); err == nil {
		return nil
	}
	c := core.NewBaseCollection(InstalledCollection)
	c.System = true
	c.Fields.Add(
		&core.TextField{Name: "name", Required: true},
		&core.TextField{Name: "version"},
		&core.TextField{Name: "sha256"},
		&core.TextField{Name: "source"},
		&core.AutodateField{Name: "created", OnCreate: true},
	)
	c.AddIndex("idx_nb_hub_installed_name", true, "name", "")
	return p.app.Save(c)
}

func (p *plugin) catalogURL() string {
	if p.cfg.CatalogURL != "" {
		return p.cfg.CatalogURL
	}
	return os.Getenv("NB_HUB_CATALOG")
}

func (p *plugin) dir() string {
	if p.cfg.FunctionsDir != nil {
		if d := p.cfg.FunctionsDir(); d != "" {
			return d
		}
	}
	return filepath.Join(filepath.Dir(p.app.DataDir()), "pb_functions")
}

func (p *plugin) fetch(u string, max int64) ([]byte, error) {
	resp, err := p.client.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s answered %d", u, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", u, max)
	}
	return b, nil
}

func (p *plugin) load() ([]entry, string, error) {
	cu := p.catalogURL()
	if cu == "" {
		return nil, "", fmt.Errorf("NB_HUB_CATALOG is not set on the server")
	}
	b, err := p.fetch(cu, 2<<20)
	if err != nil {
		return nil, cu, err
	}
	var c struct {
		Plugins []entry `json:"plugins"`
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, cu, fmt.Errorf("catalog is not valid JSON: %w", err)
	}
	return c.Plugins, cu, nil
}

func resolve(base, ref string) (string, error) {
	b, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	r, err := b.Parse(ref)
	if err != nil {
		return "", err
	}
	if r.Scheme != "http" && r.Scheme != "https" {
		return "", fmt.Errorf("only http(s) urls are allowed")
	}
	return r.String(), nil
}

func (p *plugin) installed() map[string]map[string]string {
	out := map[string]map[string]string{}
	rs, _ := p.app.FindAllRecords(InstalledCollection)
	for _, r := range rs {
		out[r.GetString("name")] = map[string]string{"version": r.GetString("version"), "sha256": r.GetString("sha256")}
	}
	return out
}

func (p *plugin) catalog(e *core.RequestEvent) error {
	list, _, err := p.load()
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	inst := p.installed()
	items := []map[string]any{}
	for _, it := range list {
		cur, ok := inst[it.Name]
		items = append(items, map[string]any{
			"name": it.Name, "version": it.Version, "description": it.Description, "type": it.Type, "license": it.License,
			"sha256": it.SHA256, "installed": ok, "installed_version": cur["version"],
			"update_available": ok && (cur["sha256"] != strings.ToLower(it.SHA256)),
		})
	}
	return e.JSON(200, map[string]any{"items": items})
}

func (p *plugin) install(e *core.RequestEvent) error {
	var in struct {
		Name          string `json:"name"`
		ConfirmSHA256 string `json:"confirm_sha256"`
	}
	if err := e.BindBody(&in); err != nil || !nameRe.MatchString(in.Name) {
		return e.BadRequestError("name is required (letters, digits, dash, underscore).", nil)
	}
	list, cu, err := p.load()
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	var it *entry
	for i := range list {
		if list[i].Name == in.Name {
			it = &list[i]
		}
	}
	if it == nil {
		return e.NotFoundError("Not in the catalog.", nil)
	}
	if it.Type != "function" {
		return e.BadRequestError("Only function plugins can be installed.", nil)
	}
	want := strings.ToLower(strings.TrimSpace(it.SHA256))
	if len(want) != 64 {
		return e.BadRequestError("The catalog entry has no valid sha256.", nil)
	}
	src, err := resolve(cu, it.URL)
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	code, err := p.fetch(src, 256<<10)
	if err != nil {
		return e.BadRequestError("Download failed: "+err.Error(), nil)
	}
	sum := sha256.Sum256(code)
	got := hex.EncodeToString(sum[:])
	if got != want {
		return e.BadRequestError("Hash mismatch: the download does not match the catalog sha256. Nothing was installed.", nil)
	}

	dst := filepath.Join(p.dir(), it.Name+".js")
	prev, _ := p.app.FindFirstRecordByData(InstalledCollection, "name", it.Name)
	if _, statErr := os.Stat(dst); statErr == nil && prev == nil {
		return e.BadRequestError("A function with that name already exists and was not installed by the Hub.", nil)
	}

	if strings.ToLower(in.ConfirmSHA256) != want {
		preview := string(code)
		if len(preview) > 4000 {
			preview = preview[:4000] + "\n... (truncated)"
		}
		action := "install"
		if prev != nil {
			action = "update"
		}
		return e.JSON(200, map[string]any{
			"confirm_required": true, "action": action, "name": it.Name, "version": it.Version, "license": it.License,
			"sha256": want, "size": len(code), "source_url": src, "code": preview,
			"how_to_confirm": "Repeat the request with confirm_sha256 set to the sha256 shown here.",
		})
	}

	if err := os.MkdirAll(p.dir(), 0o755); err != nil {
		return e.InternalServerError("", err)
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, code, 0o644); err != nil {
		return e.InternalServerError("", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return e.InternalServerError("", err)
	}
	if prev == nil {
		col, _ := p.app.FindCachedCollectionByNameOrId(InstalledCollection)
		prev = core.NewRecord(col)
		prev.Set("name", it.Name)
	}
	prev.Set("version", it.Version)
	prev.Set("sha256", got)
	prev.Set("source", src)
	if err := p.app.Save(prev); err != nil {
		return e.InternalServerError("", err)
	}
	return e.JSON(200, map[string]any{"installed": true, "name": it.Name, "version": it.Version, "sha256": got, "path": dst, "call": "/api/novabase/fn/" + it.Name, "size": strconv.Itoa(len(code))})
}

func (p *plugin) remove(e *core.RequestEvent) error {
	name := e.Request.PathValue("name")
	rec, err := p.app.FindFirstRecordByData(InstalledCollection, "name", name)
	if err != nil || !nameRe.MatchString(name) {
		return e.NotFoundError("Not installed through the Hub.", nil)
	}
	_ = os.Remove(filepath.Join(p.dir(), name+".js"))
	if err := p.app.Delete(rec); err != nil {
		return e.InternalServerError("", err)
	}
	return e.NoContent(204)
}
