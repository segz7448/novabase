// Package offlinesync provides revision-checked edits to one opt-in collection.
package offlinesync

import (
	"database/sql"
	"errors"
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

func parseSelection(selection string) (*plugin, error) {
	name, fieldList, ok := strings.Cut(selection, ":")
	if !ok || name == "" || strings.HasPrefix(name, "_") || fieldList == "" {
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

// ConfigurationReady checks that every selected field can be synced.
func ConfigurationReady(app core.App, selection string) bool {
	p, err := parseSelection(selection)
	if err != nil {
		return false
	}
	c, err := app.FindCachedCollectionByNameOrId(p.collection)
	if err != nil || !p.eligible(c) {
		return false
	}
	for field := range p.fields {
		if !p.writable(c, field) {
			return false
		}
	}
	return true
}

// Register enables sync for base collection fields listed as collection:field,field.
func Register(app core.App, selection string) error {
	if selection == "" {
		return nil
	}
	p, err := parseSelection(selection)
	if err != nil {
		return err
	}
	name := p.collection
	core.EnableAtomicRecordWrites(app)
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := e.App.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_sync_revision(
  collection_id TEXT NOT NULL, record_id TEXT NOT NULL, revision TEXT NOT NULL,
  PRIMARY KEY(collection_id, record_id))`).Execute()
		return err
	})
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
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		g := e.Router.Group("/api/novabase/offline-sync/{record}").Bind(apis.RequireAuth())
		g.GET("", p.pull)
		g.PATCH("", p.patch).Bind(apis.BodyLimit(64 << 10))
		return e.Next()
	})
	return nil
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
func (p *plugin) pack(app core.App, r *core.Record) (snapshot, error) {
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
		out, err = p.pack(tx, r)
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
		Revision string         `json:"revision"`
		Changes  map[string]any `json:"changes"`
	}
	if err := e.BindBody(&input); err != nil || len(input.Revision) != 32 || len(input.Changes) == 0 || len(input.Changes) > 32 {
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
		out, err = p.pack(tx, r)
		if err != nil {
			return err
		}
		if out.Revision != input.Revision {
			conflict = true
			return nil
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
		out, err = p.pack(tx, re.Record)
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
