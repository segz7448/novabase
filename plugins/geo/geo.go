// Package geo adds a nearby-search HTTP endpoint for collections that have a
// geoPoint field:
//
//	GET /api/geo/nearby/{collection}?field=loc&lat=37.7&lon=-122.4&radius=5000&limit=50
//
// The collection's list rule is enforced per caller exactly like the regular
// records list API, so a caller only ever sees records they could list.
// Matching records are returned with an extra "distance" prop in meters,
// sorted from nearest to farthest. Records without a set point are skipped.
package geo

import (
	"math"
	"net/http"
	"sort"
	"strconv"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/search"
)

// Base is the URL prefix of the geo endpoints.
const Base = "/api/geo"

const (
	defaultRadius = 5000.0   // meters
	maxRadius     = 500000.0 // meters
	defaultLimit  = 50
	maxLimit      = 200
)

// Register binds the geo endpoints on serve.
func Register(app core.App) {
	app.OnServe().Bind(&hook.Handler[*core.ServeEvent]{Func: func(e *core.ServeEvent) error {
		e.Router.GET(Base+"/nearby/{collection}", nearby).Bind(apis.BodyLimit(1024))
		return e.Next()
	}})
}

type hit struct {
	record   *core.Record
	distance float64
}

func nearby(e *core.RequestEvent) error {
	col, err := e.App.FindCachedCollectionByNameOrId(e.Request.PathValue("collection"))
	if err != nil || !col.IsBase() {
		return e.NotFoundError("Collection not found.", nil)
	}

	requestInfo, err := e.RequestInfo()
	if err != nil {
		return err
	}
	if col.ListRule == nil && !requestInfo.HasSuperuserAuth() {
		return e.ForbiddenError("Only superusers can perform this action.", nil)
	}

	q := e.Request.URL.Query()

	fieldName := q.Get("field")
	if fieldName == "" {
		return e.BadRequestError("Missing the geoPoint field name.", nil)
	}
	field := col.Fields.GetByName(fieldName)
	if field == nil || field.Type() != core.FieldTypeGeoPoint || (field.GetHidden() && !requestInfo.HasSuperuserAuth()) {
		return e.BadRequestError("Field is not a geoPoint field on this collection.", nil)
	}

	lat, errLat := strconv.ParseFloat(q.Get("lat"), 64)
	lon, errLon := strconv.ParseFloat(q.Get("lon"), 64)
	if errLat != nil || errLon != nil || math.IsNaN(lat) || math.IsNaN(lon) || lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return e.BadRequestError("Invalid lat or lon.", nil)
	}

	radius := defaultRadius
	if raw := q.Get("radius"); raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return e.BadRequestError("Invalid radius.", nil)
		}
		radius = math.Min(v, maxRadius)
	}

	limit := defaultLimit
	if raw := q.Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			return e.BadRequestError("Invalid limit.", nil)
		}
		limit = min(v, maxLimit)
	}

	// build the list query with the caller's list rule enforced
	query := e.App.RecordQuery(col).WithContext(e.Request.Context())
	if !requestInfo.HasSuperuserAuth() && col.ListRule != nil && *col.ListRule != "" {
		resolver := core.NewRecordFieldResolver(e.App, col, requestInfo, true)
		expr, err := search.FilterData(*col.ListRule).BuildExpr(resolver)
		if err != nil {
			return e.BadRequestError("Invalid collection list rule.", nil)
		}
		query.AndWhere(expr)
		resolver.SetAllowHiddenFields(requestInfo.HasSuperuserAuth())
		if err := resolver.UpdateQuery(query); err != nil {
			return e.BadRequestError("Invalid collection list rule.", nil)
		}
	}

	var records []*core.Record
	if err := query.All(&records); err != nil {
		return e.InternalServerError("Failed to load records.", err)
	}

	hits := make([]hit, 0, len(records))
	for _, rec := range records {
		p := rec.GetGeoPoint(fieldName)
		if p.Lat == 0 && p.Lon == 0 {
			continue // no point set
		}
		d := haversineMeters(lat, lon, p.Lat, p.Lon)
		if d <= radius {
			hits = append(hits, hit{record: rec, distance: d})
		}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].distance < hits[j].distance })
	if len(hits) > limit {
		hits = hits[:limit]
	}

	kept := make([]*core.Record, len(hits))
	for i, h := range hits {
		kept[i] = h.record
	}
	if err := apis.EnrichRecords(e, kept); err != nil {
		return e.InternalServerError("Failed to serialize records.", err)
	}

	items := make([]map[string]any, len(hits))
	for i, h := range hits {
		item := h.record.PublicExport()
		item["distance"] = math.Round(h.distance*100) / 100
		items[i] = item
	}

	return e.JSON(http.StatusOK, map[string]any{
		"items":  items,
		"count":  len(items),
		"field":  fieldName,
		"lat":    lat,
		"lon":    lon,
		"radius": radius,
	})
}

// haversineMeters returns the great-circle distance between two coordinates
// in meters.
func haversineMeters(lat1, lon1, lat2, lon2 float64) float64 {
	const earthRadius = 6371000.0 // meters
	toRad := func(deg float64) float64 { return deg * math.Pi / 180 }
	dLat := toRad(lat2 - lat1)
	dLon := toRad(lon2 - lon1)
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(toRad(lat1))*math.Cos(toRad(lat2))*
			math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * earthRadius * math.Asin(math.Sqrt(min(1, max(0, a))))
}
