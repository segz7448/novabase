// Package audit adds an append-only audit log of every record create,
// update and delete, stored in the "_nb_audit" collection.
//
// Entries record the event type, collection, record id, the authenticated
// actor (when the change came through the API), the client IP and a field
// level change markers. Values, passwords, tokens and hidden fields are not stored.
package audit

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/types"
)

// CollectionName is the name of the audit log collection.
const CollectionName = "_nb_audit"

// Config holds the plugin options.
type Config struct {
	// Skip lists additional collection names (or ids) to leave out of the log.
	Skip []string
}

type actor struct {
	id, collection, ip, method string
}

type plugin struct {
	app    core.App
	config Config
	actors sync.Map // *core.Record -> actor
}

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App, config Config) {
	if err := Register(app, config); err != nil {
		panic(err)
	}
}

// Register registers the audit log plugin.
func Register(app core.App, config Config) error {
	p := &plugin{app: app, config: config}
	fieldcrypt.Register(app)

	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if err := p.ensureCollection(); err != nil {
			return err
		}
		return fieldcrypt.EnrollRequired(e.App, CollectionName, "diff")
	})

	// request hooks only stash who is making the change
	stash := func(e *core.RecordRequestEvent) error {
		a := actor{ip: e.RealIP(), method: e.Request.Method}
		if e.Auth != nil {
			a.id = e.Auth.Id
			a.collection = e.Auth.Collection().Name
		}
		record := e.Record
		p.actors.Store(record, a)
		err := e.Next()
		// A caller-owned transaction commits after the handler returns. Keep the
		// actor until earlier registered after-success callbacks write their log.
		if tx := e.App.TxInfo(); tx != nil {
			tx.OnComplete(func(error) error { p.actors.Delete(record); return nil })
		} else {
			p.actors.Delete(record)
		}
		return err
	}
	app.OnRecordCreateRequest().Bind(&hook.Handler[*core.RecordRequestEvent]{Func: stash, Priority: -9999})
	app.OnRecordUpdateRequest().Bind(&hook.Handler[*core.RecordRequestEvent]{Func: stash, Priority: -9999})
	app.OnRecordDeleteRequest().Bind(&hook.Handler[*core.RecordRequestEvent]{Func: stash, Priority: -9999})

	app.OnRecordAfterCreateSuccess().Bind(&hook.Handler[*core.RecordEvent]{
		Func: func(e *core.RecordEvent) error { p.log(e, "create"); return e.Next() }, Priority: 9999,
	})
	app.OnRecordAfterUpdateSuccess().Bind(&hook.Handler[*core.RecordEvent]{
		Func: func(e *core.RecordEvent) error { p.log(e, "update"); return e.Next() }, Priority: 9999,
	})
	app.OnRecordAfterDeleteSuccess().Bind(&hook.Handler[*core.RecordEvent]{
		Func: func(e *core.RecordEvent) error { p.log(e, "delete"); return e.Next() }, Priority: 9999,
	})

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		bindVerify(e)
		return e.Next()
	})
	return nil
}

func (p *plugin) ensureCollection() error {
	if c, err := p.app.FindCollectionByNameOrId(CollectionName); err == nil {
		changed := false
		if c.Fields.GetByName("hash") == nil {
			c.Fields.Add(&core.NumberField{Name: "seq", OnlyInt: true}, &core.TextField{Name: "prev_hash"}, &core.TextField{Name: "hash"}, &core.TextField{Name: "ts"})
			changed = true
		}
		// chain head lookup is "latest seq": without this index every write scans the table
		if c.GetIndex("idx_nb_audit_seq") == "" {
			c.AddIndex("idx_nb_audit_seq", false, "seq", "")
			changed = true
		}
		if changed {
			return p.app.Save(c)
		}
		return nil
	}
	c := core.NewBaseCollection(CollectionName)
	c.System = true
	// nil rules: superusers only
	c.Fields.Add(
		&core.SelectField{Name: "event", Required: true, MaxSelect: 1, Values: []string{"create", "update", "delete"}},
		&core.TextField{Name: "collection", Required: true},
		&core.TextField{Name: "record"},
		&core.TextField{Name: "actor"},
		&core.TextField{Name: "actor_collection"},
		&core.TextField{Name: "ip"},
		&core.JSONField{Name: "diff", MaxSize: 2 << 20},
		&core.NumberField{Name: "seq", OnlyInt: true},
		&core.TextField{Name: "prev_hash"},
		&core.TextField{Name: "hash"},
		&core.TextField{Name: "ts"}, // hash-covered timestamp (created is set by the database layer)
		&core.AutodateField{Name: "created", OnCreate: true},
	)
	c.AddIndex("idx_nb_audit_collection", false, "collection, created", "")
	c.AddIndex("idx_nb_audit_record", false, "record", "")
	c.AddIndex("idx_nb_audit_seq", false, "seq", "")
	return p.app.Save(c)
}

func (p *plugin) skipped(col *core.Collection) bool {
	if strings.HasPrefix(col.Name, "_nb_") {
		return true
	}
	for _, s := range p.config.Skip {
		if s == col.Name || s == col.Id {
			return true
		}
	}
	return false
}

func (p *plugin) log(e *core.RecordEvent, event string) {
	col := e.Record.Collection()
	if p.skipped(col) {
		return
	}

	diff := map[string]any{}
	orig := e.Record.Original()
	for _, f := range col.Fields {
		if f.GetHidden() {
			continue
		}
		switch f.(type) {
		case *core.PasswordField, *core.AutodateField:
			continue
		}
		name := f.GetName()
		if name == "tokenKey" {
			continue
		}
		cur := e.Record.GetRaw(name)
		switch event {
		case "create", "delete":
			diff[name] = true
		case "update":
			old := orig.GetRaw(name)
			if !reflect.DeepEqual(toJSON(old), toJSON(cur)) {
				diff[name] = true
			}
		}
	}
	if event == "update" && len(diff) == 0 {
		return // nothing observable changed (e.g. only a hidden field)
	}

	var a actor
	if v, ok := p.actors.Load(e.Record); ok {
		a = v.(actor)
	}

	rec := core.NewRecord(mustCollection(e.App))
	rec.Set("event", event)
	rec.Set("collection", col.Name)
	rec.Set("record", e.Record.Id)
	rec.Set("actor", a.id)
	rec.Set("actor_collection", a.collection)
	rec.Set("ip", a.ip)
	rec.Set("diff", types.JSONRaw(mustJSON(diff)))
	if err := saveChained(e.App, rec); err != nil {
		e.App.Logger().Error("audit: failed to write entry", "error", err)
	}
}

func mustCollection(app core.App) *core.Collection {
	c, err := app.FindCachedCollectionByNameOrId(CollectionName)
	if err != nil {
		panic(err)
	}
	return c
}

func toJSON(v any) string { return string(mustJSON(v)) }

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("null")
	}
	return b
}

// Write adds a custom entry to the audit log. Other plugins use it to record
// events that are not record changes, for example AI proxy calls.
func Write(app core.App, event, collection, record, actor, actorCollection, ip string, diff map[string]any) {
	col, err := app.FindCachedCollectionByNameOrId(CollectionName)
	if err != nil {
		return
	}
	rec := core.NewRecord(col)
	rec.Set("event", event)
	rec.Set("collection", collection)
	rec.Set("record", record)
	rec.Set("actor", actor)
	rec.Set("actor_collection", actorCollection)
	rec.Set("ip", ip)
	// Custom event values can contain arguments or provider data. Keep only
	// field names from trusted callers, never the associated values.
	changed := make(map[string]bool, len(diff))
	for name := range diff {
		changed[name] = true
	}
	rec.Set("diff", types.JSONRaw(mustJSON(changed)))
	if err := saveChained(app, rec); err != nil {
		app.Logger().Error("audit: failed to write entry", "error", err)
	}
}
