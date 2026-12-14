package apis

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
	"github.com/segz7448/novabase/tools/search"
)

const aggregateLimit = 8

var aggregateSymbol = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,99}$`)
var errAggregateFilter = errors.New("unsupported aggregate filter field")

type aggregateSelection map[string]map[string]bool

// BindRecordAggregates enables app-facing, list-rule-scoped aggregates for
// explicitly configured base collections and numeric fields. The config is a
// comma-separated list of collection.field pairs; empty means disabled.
func BindRecordAggregates(root *router.Router[*core.RequestEvent], raw string) error {
	selection, err := parseAggregateSelection(raw)
	if err != nil {
		return err
	}
	root.GET("/api/novabase/aggregates/{collection}", func(e *core.RequestEvent) error { return recordsAggregate(e, selection) }).Unbind(DefaultRateLimitMiddlewareId)
	return nil
}
func parseAggregateSelection(raw string) (aggregateSelection, error) {
	out := aggregateSelection{}
	if strings.TrimSpace(raw) == "" {
		return out, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 128 {
		return nil, errors.New("aggregate configuration allows at most 128 collection.field pairs")
	}
	for _, entry := range parts {
		c, f, ok := strings.Cut(strings.TrimSpace(entry), ".")
		if !ok || !aggregateSymbol.MatchString(c) || !(f == "*" || aggregateSymbol.MatchString(f)) {
			return nil, errors.New("expected NOVABASE_AGGREGATES as collection.field pairs; use collection.* for count only")
		}
		if out[c] == nil {
			out[c] = map[string]bool{}
		}
		out[c][f] = true
	}
	return out, nil
}

type aggregateFilter struct {
	*core.RecordFieldResolver
	col *core.Collection
}

func (r aggregateFilter) Resolve(name string) (*search.ResolverResult, error) {
	if !aggregateSymbol.MatchString(name) {
		return nil, errAggregateFilter
	}
	f := r.col.Fields.GetByName(name)
	if f == nil || f.GetHidden() {
		return nil, errAggregateFilter
	}
	switch f.Type() {
	case "text", "number", "bool", "date", "autodate", "email", "url":
		return r.RecordFieldResolver.Resolve(name)
	default:
		return nil, errAggregateFilter
	}
}

type aggregateFunctions struct {
	Sum     float64  `json:"sum"`
	Average *float64 `json:"avg"`
	Min     *float64 `json:"min"`
	Max     *float64 `json:"max"`
}

func recordsAggregate(e *core.RequestEvent, selections aggregateSelection) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	col, err := e.App.FindCachedCollectionByNameOrId(e.Request.PathValue("collection"))
	if err != nil || col == nil || !col.IsBase() || col.System || selections[col.Name] == nil {
		return e.NotFoundError("Aggregates are not enabled for this collection.", nil)
	}
	if err := checkCollectionRateLimit(e, col, "list"); err != nil {
		return err
	}
	info, err := e.RequestInfo()
	if err != nil {
		return firstApiError(err, e.BadRequestError("Invalid request.", nil))
	}
	if col.ListRule == nil && !info.HasSuperuserAuth() {
		return e.ForbiddenError("This collection does not allow listing records.", nil)
	}
	values := e.Request.URL.Query()
	for _, name := range []string{"metrics", "filter"} {
		if len(values[name]) > 1 {
			return e.BadRequestError("Repeat neither metrics nor filter.", nil)
		}
	}
	var fields []string
	if raw := values.Get("metrics"); raw != "" {
		if len(raw) > aggregateLimit*101 {
			return e.BadRequestError("Too many aggregate fields.", nil)
		}
		fields = strings.Split(raw, ",")
		if len(fields) > aggregateLimit {
			return e.BadRequestError("Choose at most eight aggregate fields.", nil)
		}
		seen := map[string]bool{}
		for _, name := range fields {
			if !aggregateSymbol.MatchString(name) || seen[name] {
				return e.BadRequestError("Invalid or repeated aggregate field.", nil)
			}
			seen[name] = true
			field, ok := col.Fields.GetByName(name).(*core.NumberField)
			if !selections[col.Name][name] || !ok || field.Hidden || field.System {
				return e.BadRequestError("Aggregate field is not available.", nil)
			}
		}
	}
	db := e.App.ConcurrentDB()
	// Apply the same database resolver as list, including policy-relation joins.
	// Project the record ID and selected columns with DISTINCT before aggregating:
	// one record can match multiple joined rows, but must count only once.
	inner := db.Select("[[" + col.Name + ".id]]").Distinct(true).From(col.Name)
	for _, f := range fields {
		inner.AndSelect("[[" + col.Name + "." + f + "]]")
	}
	resolver := core.NewRecordFieldResolver(e.App, col, info, true)
	if !info.HasSuperuserAuth() && col.ListRule != nil && *col.ListRule != "" {
		exp, err := search.FilterData(*col.ListRule).BuildExpr(resolver)
		if err != nil {
			return e.InternalServerError("Could not check collection access.", nil)
		}
		inner.AndWhere(exp)
	}
	if userFilter := values.Get("filter"); userFilter != "" {
		if len(userFilter) > search.MaxFilterLength {
			return e.BadRequestError("Filter is too long.", nil)
		}
		client := aggregateFilter{core.NewRecordFieldResolver(e.App, col, info, false), col}
		exp, err := search.FilterData(userFilter).BuildExprWithLimit(client, 32)
		if err != nil {
			return e.BadRequestError("Invalid filter. Use visible scalar fields from this collection.", nil)
		}
		inner.AndWhere(exp)
	}
	if err := resolver.UpdateQuery(inner); err != nil {
		return e.InternalServerError("Could not check collection access.", nil)
	}
	built := inner.Build()
	ctx, cancel := context.WithTimeout(e.Request.Context(), 3*time.Second)
	defer cancel()
	var expressions = []string{"COUNT(*)"}
	var count int64
	accum := make([][4]sql.NullFloat64, len(fields))
	dest := []any{&count}
	for i, field := range fields {
		q := db.QuoteSimpleColumnName(field)
		for j, fn := range []string{"TOTAL", "AVG", "MIN", "MAX"} {
			expressions = append(expressions, fn+"("+q+")")
			dest = append(dest, &accum[i][j])
		}
	}
	outer := db.NewQuery("SELECT " + strings.Join(expressions, ", ") + " FROM (" + built.SQL() + ") AS aggregate_rows").Bind(built.Params()).WithContext(ctx)
	if err := outer.Row(dest...); err != nil {
		if ctx.Err() != nil {
			return router.NewApiError(http.StatusServiceUnavailable, "Aggregate query ran out of time.", nil)
		}
		return e.InternalServerError("Aggregate query could not complete.", nil)
	}
	result := map[string]aggregateFunctions{}
	for i, field := range fields {
		n := accum[i]
		if slices.ContainsFunc(n[:], func(v sql.NullFloat64) bool { return v.Valid && (math.IsNaN(v.Float64) || math.IsInf(v.Float64, 0)) }) || (count > 0 && (!n[0].Valid || !n[1].Valid || !n[2].Valid || !n[3].Valid)) {
			return router.NewApiError(http.StatusUnprocessableEntity, "The aggregate is outside the supported numeric range.", nil)
		}
		value := aggregateFunctions{Sum: n[0].Float64}
		if count > 0 {
			value.Average = &n[1].Float64
			value.Min = &n[2].Float64
			value.Max = &n[3].Float64
		}
		result[field] = value
	}
	return e.JSON(http.StatusOK, map[string]any{"count": count, "fields": result})
}
