// Package sqliteadvisor samples completed primary SQLite reads without retaining arguments or SQL.
package sqliteadvisor

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

const maxGroups = 256
const sampleSize = 128
const minimum = 5
const maxReport = 20
const ident = "([A-Za-z][A-Za-z0-9_]{0,99})"
const ticks = "`"

var shape = regexp.MustCompile(`(?i)^SELECT (?:` + ticks + ident + ticks + `\.)?\* FROM ` + ticks + ident + ticks + ` WHERE \(*` + ticks + ident + ticks + `\.` + ticks + ident + ticks + ` = \?\)*(?: LIMIT [0-9]+(?: OFFSET [0-9]+)?)?$`)

type key struct{ table, field string }
type samples struct {
	n      uint64
	window [sampleSize]time.Duration
}
type Advisor struct {
	enabled bool
	mu      sync.Mutex
	groups  map[key]*samples
	skipped uint64
}
type finding struct {
	Collection string  `json:"collection"`
	Field      string  `json:"field"`
	Count      uint64  `json:"count"`
	Sample     int     `json:"sample"`
	P95Micros  float64 `json:"p95Micros"`
	Status     string  `json:"status"`
	Suggestion string  `json:"suggestion,omitempty"`
}
type report struct {
	Enabled  bool      `json:"enabled"`
	Minimum  int       `json:"minimum"`
	Dropped  uint64    `json:"dropped"`
	Findings []finding `json:"findings"`
}

// Connect wraps an app's DB connector. Opt-in taps run only against the primary data DB.
func New(enabled bool) *Advisor { return &Advisor{enabled: enabled, groups: make(map[key]*samples)} }
func (a *Advisor) Connect(path string) (*dbx.DB, error) {
	db, err := core.DefaultDBConnect(path)
	if err == nil && a.enabled && filepath.Base(path) == "data.db" {
		db.QueryObserveFunc = a.observe
	}
	return db, err
}
func (a *Advisor) observe(elapsed time.Duration, template string, failure error) {
	if failure != nil || len(template) > 550 {
		return
	}
	m := shape.FindStringSubmatch(template)
	if m == nil || m[2] != m[3] || (m[1] != "" && m[1] != m[2]) {
		return
	}
	k := key{strings.Clone(m[2]), strings.Clone(m[4])}
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.groups[k]
	if s == nil {
		if len(a.groups) >= maxGroups {
			a.skipped++
			return
		}
		s = new(samples)
		a.groups[k] = s
	}
	s.window[s.n%sampleSize] = elapsed
	s.n++
}
func quote(n string) string { return `"` + strings.ReplaceAll(n, `"`, `""`) + `"` }

func (a *Advisor) read(ctx context.Context, app core.App) report {
	result := report{Enabled: a.enabled, Minimum: minimum, Findings: []finding{}}
	a.mu.Lock()
	result.Dropped = a.skipped
	for k, s := range a.groups {
		if s.n < minimum {
			continue
		}
		n := int(min(s.n, sampleSize))
		window := append([]time.Duration(nil), s.window[:n]...)
		slices.Sort(window)
		result.Findings = append(result.Findings, finding{Collection: k.table, Field: k.field, Count: s.n, Sample: n, P95Micros: float64(window[(n*95+99)/100-1]) / float64(time.Microsecond)})
	}
	a.mu.Unlock()
	slices.SortFunc(result.Findings, func(x, y finding) int {
		if x.P95Micros > y.P95Micros {
			return -1
		}
		if x.P95Micros < y.P95Micros {
			return 1
		}
		if x.Count > y.Count {
			return -1
		}
		if x.Count < y.Count {
			return 1
		}
		return strings.Compare(x.Collection+"."+x.Field, y.Collection+"."+y.Field)
	})
	candidates := result.Findings
	result.Findings = []finding{}
	for _, f := range candidates {
		if len(result.Findings) >= maxReport || ctx.Err() != nil {
			break
		}
		col, err := app.FindCachedCollectionByNameOrId(f.Collection)
		if err != nil || col.Name != f.Collection || col.System || col.IsView() {
			continue
		}
		field := col.Fields.GetByName(f.Field)
		if field == nil || field.GetHidden() || field.GetSystem() {
			continue
		}
		switch field.Type() {
		case "text", "number", "date", "autodate", "email", "url":
		default:
			continue
		}
		f.Status, f.Suggestion = explain(ctx, app.ConcurrentDB(), f.Collection, f.Field, field.Type())
		result.Findings = append(result.Findings, f)
	}
	return result
}

func explain(ctx context.Context, db dbx.Builder, table, field, kind string) (string, string) {
	var rows []struct {
		Detail string `db:"detail"`
	}
	var probe any = "nb_advisor_probe"
	if kind == "number" {
		probe = 1
	}
	sql := "EXPLAIN QUERY PLAN SELECT * FROM " + quote(table) + " WHERE " + quote(field) + " = {:value}"
	err := db.NewQuery(sql).WithContext(ctx).Bind(dbx.Params{"value": probe}).All(&rows)
	if err != nil || len(rows) != 1 {
		return "unavailable", ""
	}
	detail := strings.ToUpper(rows[0].Detail)
	if strings.HasPrefix(detail, "SEARCH ") {
		return "indexed", ""
	}
	if !strings.HasPrefix(detail, "SCAN ") {
		return "unavailable", ""
	}
	fingerprint := sha256.Sum256([]byte(table + "\x00" + field))
	name := fmt.Sprintf("idx_nb_advice_%x", fingerprint[:10])
	return "scan", "CREATE INDEX " + quote(name) + " ON " + quote(table) + " (" + quote(field) + ");"
}

func (a *Advisor) Register(app core.App) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET("/api/novabase/sqlite-advisor", func(e *core.RequestEvent) error {
			e.Response.Header().Set("Cache-Control", "no-store")
			ctx, cancel := context.WithTimeout(e.Request.Context(), 2*time.Second)
			defer cancel()
			return e.JSON(200, a.read(ctx, e.App))
		}).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})
}
