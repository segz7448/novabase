// Package revisions keeps a version history for records of opted-in
// collections (create, update and delete snapshots with restore) and a
// draft/publish workflow: drafts live outside the live collection until
// published. Superuser-only: history and drafts are editorial tools.
package revisions

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
)

// Base is the URL prefix of the revision and draft routes.
const Base = "/api/novabase/revisions"

const (
	rulesTable  = "_nb_revision_rules"
	revTable    = "_nb_revisions"
	draftsTable = "_nb_drafts"
	keepPer     = 50
)

var errInput = errors.New("invalid request")

// Rule enables history for one collection.
type Rule struct {
	Collection string `db:"collection" json:"collection"`
	Created    int64  `db:"created" json:"createdMs"`
}

// Revision is one stored snapshot.
type Revision struct {
	Seq        int64           `db:"seq" json:"-"`
	Collection string          `db:"collection" json:"collection"`
	Record     string          `db:"record" json:"record"`
	Version    int             `db:"version" json:"version"`
	Op         string          `db:"op" json:"op"` // create | update | delete
	Raw        string          `db:"data" json:"-"`
	Data       json.RawMessage `db:"-" json:"data"`
	Created    int64           `db:"created" json:"createdMs"`
}

// Draft is an unpublished record payload.
type Draft struct {
	ID         string          `db:"id" json:"id"`
	Collection string          `db:"collection" json:"collection"`
	Record     string          `db:"record" json:"record"` // empty for a new record
	Raw        string          `db:"data" json:"-"`
	Data       json.RawMessage `db:"-" json:"data"`
	Updated    int64           `db:"updated" json:"updatedMs"`
}

// Register binds the tables, routes and record hooks.
func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_revision_rules (
   collection TEXT PRIMARY KEY,created INTEGER NOT NULL);
   CREATE TABLE IF NOT EXISTS _nb_revisions (
   seq INTEGER PRIMARY KEY AUTOINCREMENT,collection TEXT NOT NULL,record TEXT NOT NULL,
   version INTEGER NOT NULL,op TEXT NOT NULL,data TEXT NOT NULL,created INTEGER NOT NULL);
   CREATE INDEX IF NOT EXISTS idx_nb_rev_record ON _nb_revisions(collection,record,seq DESC);
   CREATE TABLE IF NOT EXISTS _nb_drafts (
   id TEXT PRIMARY KEY,collection TEXT NOT NULL,record TEXT NOT NULL DEFAULT '',
   data TEXT NOT NULL,updated INTEGER NOT NULL);
   CREATE INDEX IF NOT EXISTS idx_nb_drafts_col ON _nb_drafts(collection,updated DESC);`).Execute()
		return err
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET(Base+"/rules", listRules).Bind(apis.RequireSuperuserAuth())
		e.Router.PUT(Base+"/rules", putRule).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		e.Router.DELETE(Base+"/rules", deleteRule).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		e.Router.GET(Base+"/history/{collection}/{record}", history).Bind(apis.RequireSuperuserAuth())
		e.Router.POST(Base+"/restore/{collection}/{record}/{version}", restore).Bind(apis.RequireSuperuserAuth())
		e.Router.GET(Base+"/drafts/{collection}", listDrafts).Bind(apis.RequireSuperuserAuth())
		e.Router.PUT(Base+"/drafts/{collection}/{id}", putDraft).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1<<20))
		e.Router.DELETE(Base+"/drafts/{collection}/{id}", deleteDraft).Bind(apis.RequireSuperuserAuth())
		e.Router.POST(Base+"/drafts/{collection}/{id}/publish", publishDraft).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})
	// snapshot after every successful write on opted-in collections
	snapshot := func(op string) func(e *core.RecordEvent) error {
		return func(e *core.RecordEvent) error {
			if err := e.Next(); err != nil {
				return err
			}
			recordRevision(e.App, e.Record, op)
			return nil
		}
	}
	app.OnRecordCreate().BindFunc(snapshot("create"))
	app.OnRecordUpdate().BindFunc(snapshot("update"))
	app.OnRecordDelete().BindFunc(snapshot("delete"))
}

// Rules returns the opted-in collections.
func Rules(app core.App) []Rule {
	rows := []Rule{}
	_ = app.DB().NewQuery("SELECT collection,created FROM " + rulesTable + " ORDER BY collection").All(&rows)
	return rows
}

func enabled(app core.App, collection string) bool {
	var n int
	_ = app.DB().NewQuery("SELECT count(*) FROM " + rulesTable + " WHERE collection={:c}").Bind(dbx.Params{"c": collection}).Row(&n)
	return n > 0
}

// recordRevision stores a full snapshot of the record's current state.
func recordRevision(app core.App, rec *core.Record, op string) {
	col := rec.Collection().Name
	if !enabled(app, col) {
		return
	}
	data := rec.PublicExport()
	protected, err := fieldcrypt.ProtectedFields(app, col)
	if err != nil {
		return
	}
	for name := range protected {
		delete(data, name)
	}
	raw, err := json.Marshal(data)
	if err != nil || len(raw) > 1<<20 {
		return
	}
	p := dbx.Params{"c": col, "r": rec.Id, "op": op, "d": string(raw), "now": time.Now().UnixMilli()}
	var version int
	_ = app.DB().NewQuery("SELECT COALESCE(MAX(version),0)+1 FROM " + revTable + " WHERE collection={:c} AND record={:r}").Bind(p).Row(&version)
	p["v"] = version
	if _, err := app.DB().NewQuery("INSERT INTO " + revTable + "(collection,record,version,op,data,created) VALUES({:c},{:r},{:v},{:op},{:d},{:now})").Bind(p).Execute(); err != nil {
		return
	}
	// cap per record
	_, _ = app.DB().NewQuery(`DELETE FROM ` + revTable + ` WHERE collection={:c} AND record={:r} AND seq <
  (SELECT COALESCE(MIN(seq),0) FROM (SELECT seq FROM ` + revTable + ` WHERE collection={:c} AND record={:r} ORDER BY seq DESC LIMIT {:keep}))`).
		Bind(dbx.Params{"c": col, "r": rec.Id, "keep": keepPer}).Execute()
}

func redactedSnapshot(app core.App, collection, raw string) (json.RawMessage, error) {
	protected, err := fieldcrypt.ProtectedFields(app, collection)
	if err != nil {
		return nil, err
	}
	if len(protected) == 0 {
		return json.RawMessage(raw), nil
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return nil, err
	}
	for name := range protected {
		delete(data, name)
	}
	return json.Marshal(data)
}

// ---- history -------------------------------------------------------------

func history(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	col := e.Request.PathValue("collection")
	rec := e.Request.PathValue("record")
	limit := 20
	if v := e.Request.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 100 {
			limit = n
		}
	}
	rows := []Revision{}
	err := e.App.DB().NewQuery("SELECT seq,collection,record,version,op,data,created FROM " + revTable + " WHERE collection={:c} AND record={:r} ORDER BY seq DESC LIMIT {:l}").
		Bind(dbx.Params{"c": col, "r": rec, "l": limit}).All(&rows)
	if err != nil {
		return e.InternalServerError("Could not read history.", nil)
	}
	for i := range rows {
		rows[i].Data, err = redactedSnapshot(e.App, col, rows[i].Raw)
		if err != nil {
			return e.InternalServerError("Could not safely read history.", nil)
		}
	}
	return e.JSON(200, map[string]any{"items": rows})
}

// restore writes a snapshot back into the live collection: an update when
// the record exists, a create with the original id when it was deleted.
func restore(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	colName := e.Request.PathValue("collection")
	recID := e.Request.PathValue("record")
	version, err := strconv.Atoi(e.Request.PathValue("version"))
	if err != nil || version < 1 {
		return e.BadRequestError("Pass a version number.", nil)
	}
	col, err := e.App.FindCachedCollectionByNameOrId(colName)
	if err != nil || col.Name == core.CollectionNameSuperusers {
		return e.NotFoundError("Collection not found.", nil)
	}
	var rev Revision
	if err := e.App.DB().NewQuery("SELECT seq,collection,record,version,op,data,created FROM " + revTable + " WHERE collection={:c} AND record={:r} AND version={:v}").
		Bind(dbx.Params{"c": col.Name, "r": recID, "v": version}).One(&rev); err != nil {
		return e.NotFoundError("Revision not found.", nil)
	}
	var snapshot map[string]any
	snapshotRaw, err := redactedSnapshot(e.App, col.Name, rev.Raw)
	if err != nil || json.Unmarshal(snapshotRaw, &snapshot) != nil {
		return e.InternalServerError("The snapshot is unreadable.", nil)
	}
	record, err := e.App.FindRecordById(col.Id, recID)
	if err != nil {
		record = core.NewRecord(col)
		record.Id = recID // restore a deleted record under its original id
		record.Set("id", recID)
	}
	for _, f := range col.Fields {
		if f.GetSystem() {
			continue
		}
		if v, ok := snapshot[f.GetName()]; ok {
			record.Set(f.GetName(), v)
		}
	}
	if err := e.App.Save(record); err != nil {
		return e.BadRequestError("Could not restore: "+err.Error(), nil)
	}
	return e.JSON(200, map[string]any{"restored": recID, "fromVersion": version})
}

// ---- drafts --------------------------------------------------------------

func validCollection(e *core.RequestEvent, name string) (*core.Collection, error) {
	col, err := e.App.FindCachedCollectionByNameOrId(name)
	if err != nil || col.Name == core.CollectionNameSuperusers {
		return nil, e.NotFoundError("Collection not found.", nil)
	}
	return col, nil
}

func listDrafts(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	col, err := validCollection(e, e.Request.PathValue("collection"))
	if err != nil {
		return err
	}
	rows := []Draft{}
	if err = e.App.DB().NewQuery("SELECT id,collection,record,data,updated FROM " + draftsTable + " WHERE collection={:c} ORDER BY updated DESC LIMIT 100").
		Bind(dbx.Params{"c": col.Name}).All(&rows); err != nil {
		return e.InternalServerError("Could not list drafts.", nil)
	}
	for i := range rows {
		rows[i].Data, err = redactedSnapshot(e.App, col.Name, rows[i].Raw)
		if err != nil {
			return e.InternalServerError("Could not safely read drafts.", nil)
		}
	}
	return e.JSON(200, map[string]any{"items": rows})
}

type draftInput struct {
	Record string          `json:"record"` // target record id for an update draft; empty for new
	Data   json.RawMessage `json:"data"`
}

func putDraft(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	col, err := validCollection(e, e.Request.PathValue("collection"))
	if err != nil {
		return err
	}
	id := e.Request.PathValue("id")
	if id != "new" && len(id) > 40 {
		return e.BadRequestError("Invalid draft id.", nil)
	}
	var in draftInput
	if e.BindBody(&in) != nil || len(in.Data) == 0 || len(in.Data) > 512<<10 {
		return e.BadRequestError("Pass the draft data as a JSON object.", nil)
	}
	var probe map[string]any
	if json.Unmarshal(in.Data, &probe) != nil || probe == nil {
		return e.BadRequestError("Pass the draft data as a JSON object.", nil)
	}
	protected, err := fieldcrypt.ProtectedFields(e.App, col.Name)
	if err != nil {
		return e.InternalServerError("Could not verify field protection.", nil)
	}
	for name := range protected {
		if _, present := probe[name]; present {
			return e.BadRequestError("Protected fields cannot be stored in a draft.", nil)
		}
	}
	if in.Record != "" {
		if _, err := e.App.FindRecordById(col.Id, in.Record); err != nil {
			return e.BadRequestError("The target record does not exist.", nil)
		}
	}
	if id == "new" {
		var stamp [12]byte
		if _, err := rand.Read(stamp[:]); err != nil {
			return e.InternalServerError("Could not save the draft.", nil)
		}
		id = hex.EncodeToString(stamp[:])
	}
	p := dbx.Params{"id": id, "c": col.Name, "r": in.Record, "d": string(in.Data), "now": time.Now().UnixMilli()}
	if _, err := e.App.DB().NewQuery(`INSERT INTO ` + draftsTable + `(id,collection,record,data,updated) VALUES({:id},{:c},{:r},{:d},{:now})
  ON CONFLICT(id) DO UPDATE SET record={:r},data={:d},updated={:now}`).Bind(p).Execute(); err != nil {
		return e.InternalServerError("Could not save the draft.", nil)
	}
	return e.JSON(200, map[string]any{"id": id})
}

func deleteDraft(e *core.RequestEvent) error {
	result, err := e.App.DB().NewQuery("DELETE FROM " + draftsTable + " WHERE collection={:c} AND id={:id}").
		Bind(dbx.Params{"c": e.Request.PathValue("collection"), "id": e.Request.PathValue("id")}).Execute()
	if err != nil {
		return e.InternalServerError("Could not delete the draft.", nil)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return e.NotFoundError("Draft not found.", nil)
	}
	return e.NoContent(http.StatusNoContent)
}

// publishDraft writes the draft into the live collection (create or update)
// and removes the draft. The write goes through the normal validation and
// hooks, including revision history when enabled.
func publishDraft(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	col, err := validCollection(e, e.Request.PathValue("collection"))
	if err != nil {
		return err
	}
	var draft Draft
	if err := e.App.DB().NewQuery("SELECT id,collection,record,data,updated FROM " + draftsTable + " WHERE collection={:c} AND id={:id}").
		Bind(dbx.Params{"c": col.Name, "id": e.Request.PathValue("id")}).One(&draft); err != nil {
		return e.NotFoundError("Draft not found.", nil)
	}
	var data map[string]any
	if json.Unmarshal([]byte(draft.Raw), &data) != nil {
		return e.InternalServerError("The draft is unreadable.", nil)
	}
	var record *core.Record
	if draft.Record != "" {
		if record, err = e.App.FindRecordById(col.Id, draft.Record); err != nil {
			return e.BadRequestError("The target record no longer exists.", nil)
		}
	} else {
		record = core.NewRecord(col)
	}
	protected, err := fieldcrypt.ProtectedFields(e.App, col.Name)
	if err != nil {
		return e.InternalServerError("Could not verify field protection.", nil)
	}
	for _, f := range col.Fields {
		if f.GetSystem() || protected[f.GetName()] {
			continue
		}
		if v, ok := data[f.GetName()]; ok {
			record.Set(f.GetName(), v)
		}
	}
	if err := e.App.Save(record); err != nil {
		return e.BadRequestError("Could not publish: "+err.Error(), nil)
	}
	_, _ = e.App.DB().NewQuery("DELETE FROM " + draftsTable + " WHERE id={:id}").Bind(dbx.Params{"id": draft.ID}).Execute()
	return e.JSON(200, map[string]any{"published": record.Id})
}

// ---- rules admin ---------------------------------------------------------

func listRules(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(200, map[string]any{"items": Rules(e.App)})
}

func putRule(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var in struct {
		Collection string `json:"collection"`
	}
	if e.BindBody(&in) != nil || in.Collection == "" {
		return e.BadRequestError("Pass a collection.", nil)
	}
	col, err := e.App.FindCachedCollectionByNameOrId(in.Collection)
	if err != nil || col.Name == core.CollectionNameSuperusers {
		return e.BadRequestError("The collection must exist.", nil)
	}
	p := dbx.Params{"c": col.Name, "now": time.Now().UnixMilli()}
	if _, err := e.App.DB().NewQuery("INSERT OR IGNORE INTO " + rulesTable + "(collection,created) VALUES({:c},{:now})").Bind(p).Execute(); err != nil {
		return e.InternalServerError("Could not save the rule.", nil)
	}
	return e.JSON(http.StatusCreated, map[string]any{"saved": true})
}

func deleteRule(e *core.RequestEvent) error {
	var in struct {
		Collection string `json:"collection"`
	}
	if e.BindBody(&in) != nil || in.Collection == "" {
		return e.BadRequestError("Pass a collection.", nil)
	}
	result, err := e.App.DB().NewQuery("DELETE FROM " + rulesTable + " WHERE collection={:c}").Bind(dbx.Params{"c": in.Collection}).Execute()
	if err != nil {
		return e.InternalServerError("Could not delete the rule.", nil)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return e.NotFoundError("Rule not found.", nil)
	}
	return e.NoContent(http.StatusNoContent)
}
