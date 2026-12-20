// Package fts adds built-in full-text search powered by SQLite FTS5.
//
// Every non-system collection gets a ranked search index over its text, editor,
// email and URL fields. The index builds itself on startup, follows record
// create/update/delete, and rebuilds when a collection's searchable fields change.
//
//	GET /api/novabase/search/{collection}?q=quick+fox&limit=20
//
// Results respect the collection's List API rule, hidden fields stay hidden,
// and each hit carries a relevance score and a highlighted snippet.
package fts

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"github.com/segz7448/novabase/tools/hook"
)

const tablePrefix = "_nb_fts_"

type plugin struct {
	app core.App
	mu  sync.Mutex
	sig map[string]string // collection id -> indexed fields signature
}

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App) {
	if err := Register(app); err != nil {
		panic(err)
	}
}

// Register registers the full-text search plugin.
func Register(app core.App) error {
	p := &plugin{app: app, sig: map[string]string{}}
	instances.Store(app, p)

	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		cols, err := e.App.FindAllCollections()
		if err != nil {
			return err
		}
		for _, c := range cols {
			if err := p.ensure(e.App, c); err != nil {
				e.App.Logger().Error("fts: failed to build index", "collection", c.Name, "error", err)
			}
		}
		return nil
	})

	bind := func(h *hook.TaggedHook[*core.RecordEvent], del bool) {
		h.Bind(&hook.Handler[*core.RecordEvent]{
			Priority: 9000,
			Func: func(e *core.RecordEvent) error {
				p.sync(e.App, e.Record, del)
				return e.Next()
			},
		})
	}
	bind(app.OnRecordAfterCreateSuccess(), false)
	bind(app.OnRecordAfterUpdateSuccess(), false)
	bind(app.OnRecordAfterDeleteSuccess(), true)

	// keep indexes in step with schema changes
	app.OnCollectionAfterUpdateSuccess().BindFunc(func(e *core.CollectionEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return p.ensure(e.App, e.Collection)
	})
	app.OnCollectionAfterCreateSuccess().BindFunc(func(e *core.CollectionEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return p.ensure(e.App, e.Collection)
	})
	app.OnCollectionAfterDeleteSuccess().BindFunc(func(e *core.CollectionEvent) error {
		p.mu.Lock()
		delete(p.sig, e.Collection.Id)
		p.mu.Unlock()
		_, _ = e.App.DB().NewQuery("DROP TABLE IF EXISTS " + quote(tablePrefix+e.Collection.Id)).Execute()
		_, _ = e.App.DB().NewQuery("DROP TABLE IF EXISTS " + quote(tablePrefix+e.Collection.Id+"_map")).Execute()
		return e.Next()
	})

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET("/api/novabase/search/{collection}", p.search)
		return e.Next()
	})
	return nil
}

func quote(s string) string { return "`" + strings.ReplaceAll(s, "`", "") + "`" }

// searchable returns the field names that are indexed for c.
func searchable(app core.App, c *core.Collection) ([]string, error) {
	if c.IsView() || strings.HasPrefix(c.Name, "_") || c.System {
		return nil, nil
	}
	protected, err := fieldcrypt.ProtectedFields(app, c.Name)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range c.Fields {
		if f.GetHidden() || protected[f.GetName()] {
			continue
		}
		switch f.(type) {
		case *core.TextField, *core.EditorField, *core.EmailField, *core.URLField:
			if f.GetName() == "password" || f.GetName() == "tokenKey" {
				continue
			}
			// auth emails can be private (emailVisibility), so they are not indexed
			if c.IsAuth() && f.GetName() == "email" {
				continue
			}
			out = append(out, f.GetName())
		}
	}
	return out, nil
}

func tableFor(c *core.Collection) string { return tablePrefix + c.Id }

// ensure (re)builds the index of c when its searchable fields changed.
func (p *plugin) ensure(app core.App, c *core.Collection) error {
	fields, err := searchable(app, c)
	if err != nil {
		return err
	}
	if len(fields) == 0 {
		return nil
	}
	sig := strings.Join(fields, ",")

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sig[c.Id] == sig {
		return nil
	}

	tbl := quote(tableFor(c))
	// does it already exist with the same columns?
	if p.sameColumns(app, tableFor(c), fields) {
		p.sig[c.Id] = sig
		return nil
	}

	cols := make([]string, len(fields))
	for i, f := range fields {
		cols[i] = quote(f)
	}
	mapTbl := quote(tableFor(c) + "_map")
	stmts := []string{
		"DROP TABLE IF EXISTS " + tbl,
		"DROP TABLE IF EXISTS " + mapTbl,
		// Turbo Engine X100: the FTS5 table cannot be searched by its record_id column
		// without scanning every row, so each record gets a numeric rowid through this map
		// and writes find their index row by rowid (O(log n) instead of O(n)).
		"CREATE TABLE " + mapTbl + " (rid INTEGER PRIMARY KEY, record_id TEXT NOT NULL UNIQUE)",
		"INSERT INTO " + mapTbl + "(record_id) SELECT id FROM " + quote(c.Name),
		fmt.Sprintf("CREATE VIRTUAL TABLE %s USING fts5(record_id UNINDEXED, %s, tokenize='unicode61 remove_diacritics 2', prefix='2 3')", tbl, strings.Join(cols, ", ")),
	}
	sel := make([]string, len(fields))
	for i, f := range fields {
		sel[i] = "COALESCE(" + quote(f) + ", '')"
	}
	stmts = append(stmts, fmt.Sprintf("INSERT INTO %s(rowid, record_id, %s) SELECT m.rid, c.id, %s FROM %s c JOIN %s m ON m.record_id = c.id",
		tbl, strings.Join(cols, ", "), strings.Join(sel, ", "), quote(c.Name), mapTbl))

	for _, s := range stmts {
		if _, err := app.DB().NewQuery(s).Execute(); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	p.sig[c.Id] = sig
	return nil
}

func (p *plugin) sameColumns(app core.App, table string, fields []string) bool {
	var names []string
	if err := app.DB().NewQuery("SELECT name FROM pragma_table_info({:t})").Bind(dbx.Params{"t": table}).Column(&names); err != nil || len(names) == 0 {
		return false
	}
	var n int
	if err := app.DB().NewQuery("SELECT count(*) FROM sqlite_master WHERE type='table' AND name={:t}").Bind(dbx.Params{"t": table + "_map"}).Row(&n); err != nil || n == 0 {
		return false
	}
	want := append([]string{"record_id"}, fields...)
	if len(names) != len(want) {
		return false
	}
	for i := range want {
		if names[i] != want[i] {
			return false
		}
	}
	return true
}

func (p *plugin) sync(app core.App, r *core.Record, deleted bool) {
	c := r.Collection()
	fields, err := searchable(app, c)
	if err != nil {
		return
	}
	if len(fields) == 0 {
		return
	}
	if err := p.ensure(app, c); err != nil {
		app.Logger().Error("fts: ensure failed", "collection", c.Name, "error", err)
		return
	}
	tbl := quote(tableFor(c))
	mapTbl := quote(tableFor(c) + "_map")
	var rid int64
	err = app.DB().NewQuery("SELECT rid FROM " + mapTbl + " WHERE record_id = {:id}").Bind(dbx.Params{"id": r.Id}).Row(&rid)
	if err == nil {
		if _, err := app.DB().NewQuery("DELETE FROM " + tbl + " WHERE rowid = {:rid}").Bind(dbx.Params{"rid": rid}).Execute(); err != nil {
			app.Logger().Error("fts: delete failed", "error", err)
			return
		}
	}
	if deleted {
		if err == nil {
			_, _ = app.DB().NewQuery("DELETE FROM " + mapTbl + " WHERE rid = {:rid}").Bind(dbx.Params{"rid": rid}).Execute()
		}
		return
	}
	if err != nil {
		res, ierr := app.DB().NewQuery("INSERT INTO " + mapTbl + "(record_id) VALUES ({:id})").Bind(dbx.Params{"id": r.Id}).Execute()
		if ierr != nil {
			app.Logger().Error("fts: map insert failed", "error", ierr)
			return
		}
		rid, _ = res.LastInsertId()
	}
	cols := make([]string, len(fields))
	selects := make([]string, len(fields))
	for i, f := range fields {
		cols[i] = quote(f)
		selects[i] = "COALESCE(" + quote(f) + ", '')"
	}
	// Index committed SQLite values, never decrypted in-memory records.
	q := fmt.Sprintf("INSERT INTO %s(rowid,record_id,%s) SELECT {:rid}, id, %s FROM %s WHERE id={:id}", tbl, strings.Join(cols, ", "), strings.Join(selects, ", "), quote(c.Name))
	if _, err := app.DB().NewQuery(q).Bind(dbx.Params{"id": r.Id, "rid": rid}).Execute(); err != nil {
		app.Logger().Error("fts: insert failed", "error", err)
	}
}

// matchQuery turns free text into a safe FTS5 query: all words must match,
// and the last word is a prefix match so search works while typing.
func matchQuery(q string) string {
	var words []string
	for _, w := range strings.FieldsFunc(q, func(r rune) bool {
		return !(r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r > 127)
	}) {
		words = append(words, `"`+w+`"`)
	}
	if len(words) == 0 {
		return ""
	}
	words[len(words)-1] += "*"
	return strings.Join(words, " ")
}

func (p *plugin) search(e *core.RequestEvent) error {
	c, err := e.App.FindCachedCollectionByNameOrId(e.Request.PathValue("collection"))
	if err != nil || c.IsView() {
		return e.NotFoundError("Missing or unsearchable collection.", err)
	}
	fields, err := searchable(e.App, c)
	if err != nil {
		return e.InternalServerError("Could not verify searchable fields.", nil)
	}
	if len(fields) == 0 {
		return e.BadRequestError("This collection has no searchable text fields.", nil)
	}
	if c.ListRule == nil && !e.HasSuperuserAuth() {
		return e.ForbiddenError("Only superusers can search this collection.", nil)
	}
	if err := p.ensure(e.App, c); err != nil {
		return e.InternalServerError("", err)
	}

	match := matchQuery(e.Request.URL.Query().Get("q"))
	if match == "" {
		return e.BadRequestError("Missing search query (q).", nil)
	}
	limit := 20
	if v, err := strconv.Atoi(e.Request.URL.Query().Get("limit")); err == nil && v > 0 && v <= 100 {
		limit = v
	}

	type hit struct {
		RecordID string  `db:"record_id"`
		Rank     float64 `db:"rank"`
		Snippet  string  `db:"snippet"`
	}
	var hits []hit
	tbl := quote(tableFor(c))
	// over-fetch so rule filtering can still fill the page
	q := fmt.Sprintf(`SELECT record_id, bm25(%[1]s) AS rank, snippet(%[1]s, -1, '<mark>', '</mark>', '…', 14) AS snippet
		FROM %[1]s WHERE %[1]s MATCH {:m} ORDER BY rank LIMIT {:l}`, tbl)
	if err := e.App.DB().NewQuery(q).Bind(dbx.Params{"m": match, "l": limit * 5}).All(&hits); err != nil {
		return e.BadRequestError("Invalid search query.", err)
	}

	info, err := e.RequestInfo()
	if err != nil {
		return e.InternalServerError("", err)
	}
	superuser := e.HasSuperuserAuth()

	items := make([]map[string]any, 0, limit)
	var kept []*core.Record
	for _, h := range hits {
		if len(items) >= limit {
			break
		}
		rec, err := e.App.FindRecordById(c, h.RecordID)
		if err != nil {
			continue
		}
		if !superuser {
			if ok, _ := e.App.CanAccessRecord(rec, info, c.ListRule); !ok {
				continue
			}
		}
		kept = append(kept, rec)
		items = append(items, map[string]any{"score": -h.Rank, "snippet": h.Snippet})
	}
	if err := apis.EnrichRecords(e, kept); err != nil {
		return e.InternalServerError("", err)
	}
	for i, rec := range kept {
		items[i]["record"] = rec
	}
	return e.JSON(http.StatusOK, map[string]any{"query": e.Request.URL.Query().Get("q"), "total": len(items), "items": items})
}

var instances sync.Map // core.App -> *plugin

// Rank returns up to n record ids of c ordered by BM25 relevance for q.
// It does not apply access rules, the caller must.
func Rank(app core.App, c *core.Collection, q string, n int) ([]string, error) {
	v, ok := instances.Load(app)
	if !ok {
		return nil, fmt.Errorf("fts plugin is not registered")
	}
	p := v.(*plugin)
	fields, err := searchable(app, c)
	if err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		return nil, fmt.Errorf("collection has no searchable text fields")
	}
	if err := p.ensure(app, c); err != nil {
		return nil, err
	}
	match := matchQuery(q)
	if match == "" {
		return nil, fmt.Errorf("empty query")
	}
	tbl := quote(tableFor(c))
	var ids []string
	err = app.DB().NewQuery(fmt.Sprintf(`SELECT record_id FROM %[1]s WHERE %[1]s MATCH {:m} ORDER BY bm25(%[1]s) LIMIT {:l}`, tbl)).
		Bind(dbx.Params{"m": match, "l": n}).Column(&ids)
	return ids, err
}
