// Package offlinesync provides revision-checked offline sync for opt-in collections.
package offlinesync

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/forms"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/security"
)

type plugin struct {
	collection string
	fields     map[string]bool
}

type snapshot struct {
	ID       string         `json:"id"`
	Revision string         `json:"revision"`
	Values   map[string]any `json:"values"`
}

var collectionName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,99}$`)

func parseSelection(selection string) (*plugin, error) {
	name, fieldList, ok := strings.Cut(selection, ":")
	if !ok || !collectionName.MatchString(name) || fieldList == "" {
		return nil, errors.New("offline sync needs collection:field,field")
	}
	p := &plugin{collection: name, fields: map[string]bool{}}
	for _, f := range strings.Split(fieldList, ",") {
		if len(f) == 0 || len(f) > 100 {
			return nil, errors.New("invalid offline sync field")
		}
		p.fields[f] = true
	}
	if len(p.fields) > 32 {
		return nil, errors.New("too many offline sync fields")
	}
	return p, nil
}

func parseSelections(selection string) ([]*plugin, error) {
	parts := strings.Split(selection, ";")
	if len(parts) > 16 {
		return nil, errors.New("offline sync supports at most 16 collections")
	}
	out := make([]*plugin, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		p, err := parseSelection(strings.TrimSpace(part))
		if err != nil {
			return nil, err
		}
		if seen[p.collection] {
			return nil, errors.New("duplicate offline sync collection")
		}
		seen[p.collection] = true
		out = append(out, p)
	}
	return out, nil
}

// ConfigurationReady checks that every selected field can be synced.
func ConfigurationReady(app core.App, selection string) bool {
	ps, err := parseSelections(selection)
	if err != nil {
		return false
	}
	for _, p := range ps {
		c, err := app.FindCachedCollectionByNameOrId(p.collection)
		if err != nil || !p.eligible(c) {
			return false
		}
		for field := range p.fields {
			if !p.writable(c, field) {
				return false
			}
		}
	}
	return true
}

// Register enables sync for base collection fields listed as collection:field,field.
func Register(app core.App, selection string) error {
	if selection == "" {
		return nil
	}
	ps, err := parseSelections(selection)
	if err != nil {
		return err
	}
	selected := map[string]bool{}
	for _, p := range ps {
		selected[p.collection] = true
	}
	core.EnableScopedAtomicRecordWrites(app, func(record *core.Record) bool {
		return record.Collection().IsBase() && selected[record.Collection().Name]
	})
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := e.App.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_sync_revision(
  collection_id TEXT NOT NULL, record_id TEXT NOT NULL, revision TEXT NOT NULL,
  PRIMARY KEY(collection_id, record_id))`).Execute()
		if err != nil {
			return err
		}
		_, err = e.App.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_sync_create_receipt (
			collection_id TEXT NOT NULL, record_id TEXT NOT NULL, actor TEXT NOT NULL,
			digest TEXT NOT NULL, expires_at INTEGER NOT NULL,
			PRIMARY KEY(collection_id, record_id))`).Execute()
		if err != nil {
			return err
		}
		_, err = e.App.DB().NewQuery(`CREATE INDEX IF NOT EXISTS _nb_sync_create_expires ON _nb_sync_create_receipt(expires_at);
CREATE TABLE IF NOT EXISTS _nb_sync_change_set (
 actor TEXT NOT NULL, request_id TEXT NOT NULL, digest TEXT NOT NULL,
 PRIMARY KEY(actor,request_id)
)`).Execute()
		return err
	})
	for _, p := range ps {
		p.track(app)
	}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST("/api/novabase/sync/change-sets", changeSetHandler(ps)).Bind(apis.RequireAuth(), apis.BodyLimit(128<<10))
		legacy := e.Router.Group("/api/novabase/offline-sync/{record}").Bind(apis.RequireAuth())
		legacy.GET("", ps[0].pull)
		legacy.PATCH("", ps[0].patch).Bind(apis.BodyLimit(64 << 10))
		for _, p := range ps {
			g := e.Router.Group("/api/novabase/sync/" + p.collection).Bind(apis.RequireAuth())
			g.GET("", p.list)
			g.POST("/slice", p.slice).Bind(apis.BodyLimit(8 << 10))
			g.POST("", p.create).Bind(apis.BodyLimit(64 << 10))
			g.GET("/{record}", p.pull)
			g.PATCH("/{record}", p.patch).Bind(apis.BodyLimit(64 << 10))
			g.DELETE("/{record}", p.remove)
		}
		return e.Next()
	})
	return nil
}

func (p *plugin) track(app core.App) {
	name := p.collection
	for _, pair := range []struct {
		h       *hook.TaggedHook[*core.RecordEvent]
		deleted bool
	}{
		{app.OnRecordCreateExecute(name), false}, {app.OnRecordUpdateExecute(name), false}, {app.OnRecordDeleteExecute(name), true},
	} {
		pair.h.Bind(&hook.Handler[*core.RecordEvent]{Priority: -80, Func: func(e *core.RecordEvent) error {
			if err := e.Next(); err != nil {
				return err
			}
			if !p.eligible(e.Record.Collection()) {
				return nil
			}
			if _, ok := e.App.NonconcurrentDB().(*dbx.Tx); !ok {
				return errors.New("sync revision requires a primary transaction")
			}
			args := keys(e.Record)
			sql := `DELETE FROM _nb_sync_revision WHERE collection_id={:col} AND record_id={:rec}`
			if !pair.deleted {
				args["rev"] = security.RandomString(32)
				sql = `INSERT INTO _nb_sync_revision(collection_id,record_id,revision) VALUES ({:col},{:rec},{:rev}) ON CONFLICT(collection_id,record_id) DO UPDATE SET revision=excluded.revision`
			}
			_, err := e.App.DB().NewQuery(sql).Bind(args).Execute()
			return err
		}})
	}
}

func keys(r *core.Record) dbx.Params { return dbx.Params{"col": r.Collection().Id, "rec": r.Id} }
func (p *plugin) eligible(c *core.Collection) bool {
	return c.Name == p.collection && !c.System && !c.IsView() && !c.IsAuth()
}
func (p *plugin) writable(c *core.Collection, name string) bool {
	if !p.fields[name] {
		return false
	}
	f := c.Fields.GetByName(name)
	if f == nil || f.GetHidden() || f.GetSystem() {
		return false
	}
	switch f.Type() {
	case "text", "bool", "number", "select", "date":
		return true
	}
	return false
}
func (p *plugin) readable(app core.App, e *core.RequestEvent, action string) (*core.Record, *core.RequestInfo, error) {
	c, err := app.FindCachedCollectionByNameOrId(p.collection)
	if err != nil || !p.eligible(c) {
		return nil, nil, e.NotFoundError("", nil)
	}
	if err := apis.CheckRecordActionRateLimit(e, c, action); err != nil {
		return nil, nil, err
	}
	r, err := app.FindRecordById(c, e.Request.PathValue("record"))
	if err != nil {
		return nil, nil, e.NotFoundError("", nil)
	}
	info, err := e.RequestInfo()
	if err != nil {
		return nil, nil, err
	}
	view := *info
	view.Method = "GET"
	view.Body = nil
	if ok, _ := app.CanAccessRecord(r, &view, c.ViewRule); !ok {
		return nil, nil, e.NotFoundError("", nil)
	}
	return r, info, nil
}
func (p *plugin) pack(app core.App, e *core.RequestEvent, r *core.Record) (snapshot, error) {
	view := &core.RequestEvent{}
	view.App, view.Auth, view.Request = app, e.Auth, e.Request.Clone(e.Request.Context())
	view.SetAll(e.GetAll())
	view.Request.Method = "GET"
	view.Request.Body = nil
	view.Request.ContentLength = 0
	view.Request.TransferEncoding = nil
	view.Request.URL.RawQuery = ""
	view.Request.Header.Del("Content-Type")
	if err := apis.EnrichRecord(view, r); err != nil {
		return snapshot{}, err
	}
	out := snapshot{ID: r.Id, Values: map[string]any{}}
	err := app.DB().NewQuery(`SELECT revision FROM _nb_sync_revision WHERE collection_id={:col} AND record_id={:rec}`).Bind(keys(r)).Row(&out.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		// Existing rows are readable before their first tracked mutation. Use
		// an opaque seeded revision so an older cached row cannot match a new row.
		args := keys(r)
		args["rev"] = security.RandomString(32)
		_, err = app.DB().NewQuery(`INSERT INTO _nb_sync_revision(collection_id,record_id,revision) VALUES ({:col},{:rec},{:rev})`).Bind(args).Execute()
		if err == nil {
			out.Revision = args["rev"].(string)
		}
	}
	for field, v := range r.PublicExport() {
		if p.writable(r.Collection(), field) {
			out.Values[field] = v
		}
	}
	return out, err
}
func (p *plugin) pull(e *core.RequestEvent) error {
	var out snapshot
	err := e.App.RunInTransaction(func(tx core.App) error {
		r, _, err := p.readable(tx, e, "view")
		if err != nil {
			return err
		}
		out, err = p.pack(tx, e, r)
		return err
	})
	if err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(200, out)
}
func (p *plugin) patch(e *core.RequestEvent) error {
	var input struct {
		Revision   string         `json:"revision"`
		Changes    map[string]any `json:"changes"`
		BaseValues map[string]any `json:"baseValues,omitempty"`
	}
	if err := e.BindBody(&input); err != nil || len(input.Revision) != 32 || len(input.Changes) == 0 || len(input.Changes) > 32 || !validBase(input.BaseValues, input.Changes) {
		return e.BadRequestError("A revision and one or more field changes are required.", nil)
	}
	var out snapshot
	conflict := false
	err := e.App.RunInTransaction(func(tx core.App) error {
		r, req, err := p.readable(tx, e, "update")
		if err != nil {
			return err
		}
		for f := range input.Changes {
			if !p.writable(r.Collection(), f) {
				return e.BadRequestError("A field is not writable through offline sync.", nil)
			}
		}
		patch := *req
		patch.Body = input.Changes
		patch.Method = "PATCH"
		if ok, _ := tx.CanAccessRecord(r, &patch, r.Collection().UpdateRule); !ok {
			return e.NotFoundError("", nil)
		}
		out, err = p.pack(tx, e, r)
		if err != nil {
			return err
		}
		if out.Revision != input.Revision {
			merge, alreadyApplied := compareBase(input.BaseValues, input.Changes, out.Values)
			if !merge {
				conflict = true
				return nil
			}
			if alreadyApplied {
				return nil
			}
		}
		if err := apis.ValidateInternalRequest(tx, e, &core.InternalRequest{
			Method: http.MethodPatch,
			URL:    "/api/collections/" + url.PathEscape(r.Collection().Name) + "/records/" + url.PathEscape(r.Id),
			Body:   input.Changes,
		}, core.RequestInfoContextDefault); err != nil {
			return err
		}

		form := forms.NewRecordUpsert(tx, r)
		form.SetContext(e.Request.Context())
		if e.HasSuperuserAuth() {
			form.GrantSuperuserAccess()
		}
		form.Load(input.Changes)
		re := &core.RecordRequestEvent{RequestEvent: e, Collection: r.Collection(), Record: r}
		oldApp, oldReq := e.App, *req
		e.App = tx
		*req = patch
		defer func() { e.App = oldApp; *req = oldReq }()
		if err := tx.OnRecordUpdateRequest().Trigger(re, func(ev *core.RecordRequestEvent) error {
			form.SetApp(ev.App)
			form.SetRecord(ev.Record)
			return form.Submit()
		}); err != nil {
			return e.BadRequestError("Offline edit could not be applied.", err)
		}
		// A write may make the row inaccessible. Return only an acknowledgment
		// in that case, so the client drops the cached record and its values.
		view := *req
		view.Method = "GET"
		view.Body = nil
		if ok, _ := tx.CanAccessRecord(re.Record, &view, r.Collection().ViewRule); !ok {
			out = snapshot{ID: r.Id}
			return nil
		}
		out, err = p.pack(tx, e, re.Record)
		return err
	})
	if err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	if conflict {
		return e.JSON(409, out)
	}
	return e.JSON(200, out)
}
