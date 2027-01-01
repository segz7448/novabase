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

var shape = regexp.MustCompile(`(?i)^SELECT (?:` + ticks + ident + ticks + `\.)?\* FROM ` + ticks + ident + ticks + ` WHERE \(*` + ticks + ident + ticks + `\.` + ticks + ident + ticks + ` = \?\)*(?: ORDER BY ` + ticks + ident + ticks + `\.` + ticks + ident + ticks + ` (ASC|DESC))?(?: LIMIT [0-9]+(?: OFFSET [0-9]+)?)?$`)

type key struct{ table, field, order, direction string }
type samples struct {
	n      uint64
	window [sampleSize]time.Duration
}
type Advisor struct {
	enabled bool
	mu      sync.Mutex
	groups  map[key]*samples
	skipped uint64

	// Set both before the database opens. Each is a separate opt-in.
	Profile   bool // time every read, grouped by SQL with literals removed
	AutoIndex bool // create indexes for slow, frequent, recognized filters

	shapes        map[string]*samples
	shapeTotal    map[string]time.Duration
	shapesSkipped uint64
}
type finding struct {
	Collection string  `json:"collection"`
	Field      string  `json:"field"`
	SortField  string  `json:"sortField,omitempty"`
	Direction  string  `json:"direction,omitempty"`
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

	ProfileEnabled bool        `json:"profileEnabled"`
	ProfileDropped uint64      `json:"profileDropped"`
	Profile        []profiled  `json:"profile"`
	AutoIndex      bool        `json:"autoIndex"`
	AutoIndexes    []autoIndex `json:"autoIndexes"`
}

// Connect wraps an app's DB connector. Opt-in taps run only against the primary data DB.
func New(enabled bool) *Advisor { return &Advisor{enabled: enabled, groups: make(map[key]*samples)} }
func (a *Advisor) Connect(path string) (*dbx.DB, error) {
	db, err := core.DefaultDBConnect(path)
	if err == nil && (a.enabled || a.Profile) && filepath.Base(path) == "data.db" {
		db.QueryObserveFunc = a.observe
	}
	return db, err
}
func (a *Advisor) observe(elapsed time.Duration, template string, failure error) {
	if failure != nil {
		return
	}
	if a.Profile {
		a.profile(elapsed, template)
	}
	if !a.enabled || len(template) > 800 {
		return
	}
	m := shape.FindStringSubmatch(template)
	if m == nil || m[2] != m[3] || (m[1] != "" && m[1] != m[2]) || (m[5] != "" && (m[5] != m[2] || m[6] == m[4])) {
		return
	}
	k := key{strings.Clone(m[2]), strings.Clone(m[4]), strings.Clone(m[6]), strings.ToUpper(strings.Clone(m[7]))}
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
		result.Findings = append(result.Findings, finding{Collection: k.table, Field: k.field, SortField: k.order, Direction: k.direction, Count: s.n, Sample: n, P95Micros: float64(window[(n*95+99)/100-1]) / float64(time.Microsecond)})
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
		return strings.Compare(x.Collection+"."+x.Field+"."+x.SortField+"."+x.Direction, y.Collection+"."+y.Field+"."+y.SortField+"."+y.Direction)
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
		if !eligible(field) || (f.SortField != "" && !eligible(col.Fields.GetByName(f.SortField))) {
			continue
		}
		f.Status, f.Suggestion = explain(ctx, app.ConcurrentDB(), key{f.Collection, f.Field, f.SortField, f.Direction}, field.Type())
		result.Findings = append(result.Findings, f)
	}
	return result
}

func eligible(field core.Field) bool {
	if field == nil || field.GetHidden() || field.GetSystem() {
		return false
	}
	switch field.Type() {
	case "text", "number", "date", "autodate", "email", "url":
		return true
	}
	return false
}

func explain(ctx context.Context, db dbx.Builder, k key, kind string) (string, string) {
	var rows []struct {
		Detail string `db:"detail"`
	}
	var probe any = "nb_advisor_probe"
	if kind == "number" {
		probe = 1
	}
	sql := "EXPLAIN QUERY PLAN SELECT * FROM " + quote(k.table) + " WHERE " + quote(k.field) + " = {:value}"
	if k.order != "" {
		if k.direction != "ASC" && k.direction != "DESC" {
			return "unavailable", ""
		}
		sql += " ORDER BY " + quote(k.order) + " " + k.direction + " LIMIT 30"
	}
	err := db.NewQuery(sql).WithContext(ctx).Bind(dbx.Params{"value": probe}).All(&rows)
	if err != nil || len(rows) == 0 || len(rows) > 2 {
		return "unavailable", ""
	}
	detail := strings.ToUpper(rows[0].Detail)
	search, scan := strings.HasPrefix(detail, "SEARCH "), strings.HasPrefix(detail, "SCAN ")
	if !search && !scan {
		return "unavailable", ""
	}
	needsSort := len(rows) == 2
	if needsSort && (k.order == "" || strings.ToUpper(rows[1].Detail) != "USE TEMP B-TREE FOR ORDER BY") {
		return "unavailable", ""
	}
	if search && !needsSort {
		return "indexed", ""
	}
	status := "scan"
	if needsSort {
		status = "sort"
	}
	fingerprint := k.table + "\x00" + k.field
	columns := quote(k.field)
	if k.order != "" {
		// The leading equality fixes its index key; SQLite can read the second
		// key in either direction, so both sort directions share a candidate.
		fingerprint += "\x00" + k.order
		columns += ", " + quote(k.order)
	}
	hash := sha256.Sum256([]byte(fingerprint))
	name := fmt.Sprintf("idx_nb_advice_%x", hash[:10])
	return status, "CREATE INDEX " + quote(name) + " ON " + quote(k.table) + " (" + columns + ");"
}

func (a *Advisor) Register(app core.App) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET("/api/novabase/sqlite-advisor", func(e *core.RequestEvent) error {
			e.Response.Header().Set("Cache-Control", "no-store")
			ctx, cancel := context.WithTimeout(e.Request.Context(), 2*time.Second)
			defer cancel()
			result := a.read(ctx, e.App)
			a.readProfile(&result)
			result.AutoIndex = a.AutoIndex
			result.AutoIndexes = autoIndexes(e.App)
			return e.JSON(200, result)
		}).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})
	if a.AutoIndex {
		a.runAutoIndex(app)
	}
}
