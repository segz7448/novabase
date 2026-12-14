// Package prompts is a small versioned prompt library.
//
// A prompt has a name and numbered versions. Templates use {{variable}}
// placeholders. Declared defaults fill in missing values; a variable with no
// value and no default is an error, so a prompt never goes out half filled.
//
//	POST /api/novabase/prompts/{name}          superuser: add a new version
//	     {"template":"Hello {{who}}","defaults":{"who":"world"},"notes":"..."}
//	GET  /api/novabase/prompts                 superuser: list names and latest versions
//	GET  /api/novabase/prompts/{name}          fetch latest (or ?version=N), without rendering
//	POST /api/novabase/prompts/{name}/render   {"vars":{...},"version":N} returns the rendered text
//
// Fetch and render are open to superusers and to API keys with the "prompts"
// scope. Old versions are kept, so a caller can pin a version.
package prompts

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/apikeys"
	"github.com/segz7448/novabase/tools/types"
)

const CollectionName = "_nb_prompts"

var placeholder = regexp.MustCompile(`\{\{\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*\}\}`)

// Vars returns the distinct variable names used in a template.
func Vars(tpl string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, m := range placeholder.FindAllStringSubmatch(tpl, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	sort.Strings(out)
	return out
}

// Render fills the template. Values must be strings, numbers or bools.
func Render(tpl string, defaults, vars map[string]any) (string, error) {
	var missing []string
	out := placeholder.ReplaceAllStringFunc(tpl, func(m string) string {
		name := placeholder.FindStringSubmatch(m)[1]
		v, ok := vars[name]
		if !ok {
			v, ok = defaults[name]
		}
		if !ok {
			missing = append(missing, name)
			return m
		}
		return fmt.Sprint(v)
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("missing variables: %v", missing)
	}
	return out, nil
}

type plugin struct{ app core.App }

// MustRegister registers the plugin.
func MustRegister(app core.App) {
	p := &plugin{app: app}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if err := p.ensure(); err != nil {
			return err
		}
		e.Router.GET("/api/novabase/prompts", p.list)
		e.Router.POST("/api/novabase/prompts/{name}", p.add)
		e.Router.GET("/api/novabase/prompts/{name}", p.get)
		e.Router.POST("/api/novabase/prompts/{name}/render", p.render)
		if err := p.registerRegression(e); err != nil {
			return err
		}
		return e.Next()
	})
}

func (p *plugin) ensure() error {
	if _, err := p.app.FindCollectionByNameOrId(CollectionName); err == nil {
		return nil
	}
	c := core.NewBaseCollection(CollectionName)
	c.System = true
	c.Fields.Add(
		&core.TextField{Name: "name", Required: true},
		&core.NumberField{Name: "version", OnlyInt: true, Required: true},
		&core.TextField{Name: "template", Required: true, Max: 200000},
		&core.JSONField{Name: "defaults", MaxSize: 100000},
		&core.TextField{Name: "notes", Max: 5000},
		&core.AutodateField{Name: "created", OnCreate: true},
	)
	c.AddIndex("idx_nb_prompts_name_version", true, "name, version", "")
	return p.app.Save(c)
}

func allowed(e *core.RequestEvent) bool {
	if e.HasSuperuserAuth() {
		return true
	}
	k := apikeys.FromRequest(e)
	return k != nil && k.Has("prompts")
}

func (p *plugin) find(name string, version int) (*core.Record, error) {
	if version > 0 {
		return p.app.FindFirstRecordByFilter(CollectionName, "name = {:n} && version = {:v}", dbx.Params{"n": name, "v": version})
	}
	rs, err := p.app.FindRecordsByFilter(CollectionName, "name = {:n}", "-version", 1, 0, dbx.Params{"n": name})
	if err != nil || len(rs) == 0 {
		return nil, fmt.Errorf("not found")
	}
	return rs[0], nil
}

func view(r *core.Record) map[string]any {
	var defaults map[string]any
	_ = r.UnmarshalJSONField("defaults", &defaults)
	return map[string]any{
		"name": r.GetString("name"), "version": r.GetInt("version"), "template": r.GetString("template"),
		"defaults": defaults, "variables": Vars(r.GetString("template")), "notes": r.GetString("notes"),
		"created": r.GetString("created"),
	}
}

func (p *plugin) list(e *core.RequestEvent) error {
	if !e.HasSuperuserAuth() {
		return e.ForbiddenError("Superuser only.", nil)
	}
	type row struct {
		Name     string `db:"name" json:"name"`
		Latest   int    `db:"latest" json:"latest_version"`
		Versions int    `db:"n" json:"versions"`
	}
	rows := []row{}
	err := p.app.DB().NewQuery("SELECT name, MAX(version) AS latest, COUNT(*) AS n FROM " + CollectionName + " GROUP BY name ORDER BY name").All(&rows)
	if err != nil {
		return e.InternalServerError("", err)
	}
	return e.JSON(200, map[string]any{"items": rows})
}

func (p *plugin) add(e *core.RequestEvent) error {
	if !e.HasSuperuserAuth() {
		return e.ForbiddenError("Superuser only.", nil)
	}
	name := e.Request.PathValue("name")
	if !regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,80}$`).MatchString(name) {
		return e.BadRequestError("Name must be 1-80 letters, digits, dot, dash or underscore.", nil)
	}
	var in struct {
		Template string         `json:"template"`
		Defaults map[string]any `json:"defaults"`
		Notes    string         `json:"notes"`
	}
	if err := e.BindBody(&in); err != nil || in.Template == "" {
		return e.BadRequestError("template is required.", nil)
	}
	next := 1
	if cur, err := p.find(name, 0); err == nil {
		next = cur.GetInt("version") + 1
	}
	r := core.NewRecord(mustCol(p.app))
	r.Set("name", name)
	r.Set("version", next)
	r.Set("template", in.Template)
	d := in.Defaults
	if d == nil {
		d = map[string]any{}
	}
	r.Set("defaults", types.JSONRaw(mustJSON(d)))
	r.Set("notes", in.Notes)
	if err := p.app.Save(r); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	return e.JSON(200, view(r))
}

func (p *plugin) get(e *core.RequestEvent) error {
	if !allowed(e) {
		return e.ForbiddenError("Superuser or an API key with the prompts scope required.", nil)
	}
	v, _ := strconv.Atoi(e.Request.URL.Query().Get("version"))
	r, err := p.find(e.Request.PathValue("name"), v)
	if err != nil {
		return e.NotFoundError("Prompt or version not found.", nil)
	}
	return e.JSON(200, view(r))
}

func (p *plugin) render(e *core.RequestEvent) error {
	if !allowed(e) {
		return e.ForbiddenError("Superuser or an API key with the prompts scope required.", nil)
	}
	var in struct {
		Vars    map[string]any `json:"vars"`
		Version int            `json:"version"`
	}
	if err := e.BindBody(&in); err != nil {
		return e.BadRequestError("Invalid body.", nil)
	}
	r, err := p.find(e.Request.PathValue("name"), in.Version)
	if err != nil {
		return e.NotFoundError("Prompt or version not found.", nil)
	}
	var defaults map[string]any
	_ = r.UnmarshalJSONField("defaults", &defaults)
	out, err := Render(r.GetString("template"), defaults, in.Vars)
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	return e.JSON(200, map[string]any{"name": r.GetString("name"), "version": r.GetInt("version"), "text": out})
}

func mustCol(app core.App) *core.Collection {
	c, err := app.FindCachedCollectionByNameOrId(CollectionName)
	if err != nil {
		panic(err)
	}
	return c
}

func mustJSON(v any) []byte {
	b, _ := jsonMarshal(v)
	return b
}

var jsonMarshal = json.Marshal
