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
	"crypto/rand"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"github.com/segz7448/novabase/tools/hook"
)

const tablePrefix = "_nb_fts_"

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App) {
	if err := Register(app); err != nil {
		panic(err)
	}
}

// Register registers the full-text search plugin.
func Register(app core.App) error {
	core.AddSchemaGuard(app, core.SchemaGuard{
		Before: func(tx core.App, c *core.Collection) error { return dropTriggers(tx, c) },
		After:  ensureIndex,
	})
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		cols, err := e.App.FindAllCollections()
		if err != nil {
			return err
		}
		for _, c := range cols {
			if err := ensureIndex(e.App, c); err != nil {
				return fmt.Errorf("fts index for %s: %w", c.Name, err)
			}
		}
		return nil
	})
	app.OnCollectionDeleteExecute().Bind(&hook.Handler[*core.CollectionEvent]{Priority: -100, Func: func(e *core.CollectionEvent) error {
		// The core delete already runs in a transaction.
		if err := dropIndex(e.App, e.Collection); err != nil {
			return err
		}
		return e.Next()
	}})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET("/api/novabase/search/{collection}", search)
		return e.Next()
	})
	return nil
}

// Double quote SQLite identifiers. Collection and field names are metadata,
// never interpolated from raw query parameters.
func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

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
			if name := strings.ToLower(f.GetName()); name == "password" || name == "tokenkey" || name == "record_id" || name == "rank" || name == "rowid" || name == strings.ToLower(tableFor(c)) {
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

// matchQuery keeps client input literal; it is never accepted as FTS syntax.
func matchQuery(q string) string { return buildMatch(q, "prefix") }

func buildMatch(q, mode string) string {
	var words []string
	for _, w := range strings.FieldsFunc(q, func(r rune) bool {
		return !(r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || unicode.Is(unicode.Co, r))
	}) {
		if len(words) == 32 {
			return ""
		}
		words = append(words, w)
	}
	if len(words) == 0 {
		return ""
	}
	if mode == "phrase" {
		return `"` + strings.Join(words, " ") + `"`
	}
	for i := range words {
		words[i] = `"` + words[i] + `"`
	}
	if mode == "prefix" {
		words[len(words)-1] += "*"
	}
	return strings.Join(words, " ")
}

func search(e *core.RequestEvent) error {
	c, err := e.App.FindCachedCollectionByNameOrId(e.Request.PathValue("collection"))
	if err != nil || c.IsView() {
		return e.NotFoundError("Missing or unsearchable collection.", err)
	}
	if c.ListRule == nil && !e.HasSuperuserAuth() {
		return e.ForbiddenError("Only superusers can search this collection.", nil)
	}
	params := e.Request.URL.Query()
	raw := params.Get("q")
	mode := params.Get("mode")
	if mode == "" {
		mode = "prefix"
	}
	if len(raw) > 2048 || (mode != "prefix" && mode != "exact" && mode != "phrase") {
		return e.BadRequestError("Invalid search query or mode.", nil)
	}
	match := buildMatch(raw, mode)
	if match == "" {
		return e.BadRequestError("Send a nonempty search query (up to 32 terms).", nil)
	}
	fields, err := searchable(e.App, c)
	if err != nil {
		return e.InternalServerError("Could not verify searchable fields.", nil)
	}
	if len(fields) == 0 {
		return e.BadRequestError("This collection has no searchable text fields.", nil)
	}
	if field := params.Get("field"); field != "" {
		found := false
		for _, f := range fields {
			if f == field {
				found = true
				break
			}
		}
		if !found {
			return e.BadRequestError("Unknown searchable field.", nil)
		}
		match = quote(field) + " : (" + match + ")"
	}
	if err := ensureReady(e.App, c); err != nil {
		return e.InternalServerError("Search index unavailable.", err)
	}

	limit := 20
	if v, err := strconv.Atoi(e.Request.URL.Query().Get("limit")); err == nil && v > 0 && v <= 100 {
		limit = v
	}

	type hit struct {
		RecordID string  `db:"record_id"`
		Rank     float64 `db:"rank_score"`
		Snippet  string  `db:"snippet"`
	}
	var hits []hit
	tbl := quote(tableFor(c))
	candidates := limit
	if !e.HasSuperuserAuth() && c.ListRule != nil && *c.ListRule != "" {
		candidates *= 5
	}
	nonce := rand.Text()
	left, right := "["+nonce+"[", "]"+nonce+"]"
	q := fmt.Sprintf(`SELECT record_id, bm25(%[1]s) AS rank_score, snippet(%[1]s,-1,{:left},{:right},'…',14) AS snippet
   FROM %[1]s WHERE %[1]s MATCH {:m} ORDER BY rank_score LIMIT {:l}`, tbl)
	if err := e.App.DB().NewQuery(q).WithContext(e.Request.Context()).Bind(dbx.Params{"m": match, "l": candidates, "left": left, "right": right}).All(&hits); err != nil {
		return e.InternalServerError("Could not query search index.", err)
	}

	info, err := e.RequestInfo()
	if err != nil {
		return e.InternalServerError("", err)
	}
	superuser := e.HasSuperuserAuth()

	items := make([]map[string]any, 0, limit)
	var kept []*core.Record
	// Fetch a page in rank order without one database round-trip per record.
	// The List API rule still guards each candidate before serializing a hit.
	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.RecordID)
	}
	if len(ids) != 0 {
		records, err := e.App.FindRecordsByIds(c, ids)
		if err != nil {
			return e.InternalServerError("Could not load search records.", err)
		}
		byID := make(map[string]*core.Record, len(records))
		for _, r := range records {
			byID[r.Id] = r
		}
		for _, h := range hits {
			if len(items) == limit {
				break
			}
			rec := byID[h.RecordID]
			if rec == nil {
				continue
			}
			if !superuser {
				if ok, _ := e.App.CanAccessRecord(rec, info, c.ListRule); !ok {
					continue
				}
			}
			kept = append(kept, rec)
			snippet := strings.ReplaceAll(strings.ReplaceAll(html.EscapeString(h.Snippet), left, "<mark>"), right, "</mark>")
			items = append(items, map[string]any{"score": -h.Rank, "snippet": snippet})
		}
	}
	if err := apis.EnrichRecords(e, kept); err != nil {
		return e.InternalServerError("", err)
	}
	for i, rec := range kept {
		items[i]["record"] = rec
	}
	return e.JSON(http.StatusOK, map[string]any{"query": e.Request.URL.Query().Get("q"), "total": len(items), "items": items})
}

// Rank returns up to n record ids ordered by BM25. It does not apply
// access rules; callers must do so before using the results.
func Rank(app core.App, c *core.Collection, q string, n int) ([]string, error) {
	if n <= 0 || n > 500 || len(q) > 2048 {
		return nil, fmt.Errorf("invalid text rank limit or query")
	}
	match := matchQuery(q)
	if match == "" {
		return nil, fmt.Errorf("empty or oversized query")
	}
	fields, err := searchable(app, c)
	if err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		return nil, fmt.Errorf("collection has no searchable text fields")
	}
	if err := ensureReady(app, c); err != nil {
		return nil, err
	}
	tbl := quote(tableFor(c))
	var ids []string
	err = app.DB().NewQuery(fmt.Sprintf(`SELECT record_id FROM %[1]s WHERE %[1]s MATCH {:m} ORDER BY rank LIMIT {:l}`, tbl)).
		Bind(dbx.Params{"m": match, "l": n}).Column(&ids)
	return ids, err
}
