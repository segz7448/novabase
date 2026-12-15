package geo

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

type fixture struct {
	app *novabase.NovaBase
	h   http.Handler
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })

	col := core.NewCollection("base", "places")
	col.Fields.Add(
		&core.TextField{Name: "name"},
		&core.GeoPointField{Name: "loc"},
		&core.BoolField{Name: "listed"},
	)
	public := ""
	col.ListRule = &public // guests may list
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}

	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: r}); err != nil {
		t.Fatal(err)
	}
	h, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{app: app, h: h}
}

func addPlace(t *testing.T, f *fixture, name string, lat, lon float64, listed bool) *core.Record {
	t.Helper()
	col, _ := f.app.FindCollectionByNameOrId("places")
	r := core.NewRecord(col)
	r.Set("name", name)
	r.Set("loc", map[string]any{"lat": lat, "lon": lon})
	r.Set("listed", listed)
	if err := f.app.Save(r); err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *fixture) get(t *testing.T, target string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest("GET", target, nil)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	var body map[string]any
	json.Unmarshal(rec.Body.Bytes(), &body)
	return rec, body
}

func TestHaversine(t *testing.T) {
	// SF to LA is roughly 559 km
	d := haversineMeters(37.7749, -122.4194, 34.0522, -118.2437)
	if d < 500000 || d > 620000 {
		t.Fatalf("unexpected SF-LA distance: %v", d)
	}
	if d := haversineMeters(10, 10, 10, 10); d != 0 {
		t.Fatalf("expected 0 for identical points, got %v", d)
	}
}

func TestNearbyReturnsSortedWithDistance(t *testing.T) {
	f := setup(t)
	// Golden Gate Park area points
	addPlace(t, f, "near", 37.7700, -122.4700, true)
	addPlace(t, f, "far", 37.8044, -122.2712, true) // Oakland, ~20km
	addPlace(t, f, "nopoint", 0, 0, true)

	res, body := f.get(t, Base+"/nearby/places?field=loc&lat=37.7694&lon=-122.4862&radius=50000")
	if res.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", res.Code, res.Body.String())
	}
	items, _ := body["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %v (%v)", len(items), body)
	}
	first, _ := items[0].(map[string]any)
	second, _ := items[1].(map[string]any)
	if first["name"] != "near" || second["name"] != "far" {
		t.Fatalf("expected nearest-first ordering, got %v then %v", first["name"], second["name"])
	}
	d1, _ := first["distance"].(float64)
	d2, _ := second["distance"].(float64)
	if d1 <= 0 || d1 >= d2 {
		t.Fatalf("expected increasing distances, got %v then %v", d1, d2)
	}
}

func TestNearbyRadiusFilters(t *testing.T) {
	f := setup(t)
	addPlace(t, f, "near", 37.7700, -122.4700, true)
	addPlace(t, f, "far", 34.0522, -118.2437, true) // LA

	_, body := f.get(t, Base+"/nearby/places?field=loc&lat=37.7694&lon=-122.4862&radius=10000")
	items, _ := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected only the near record inside 10km, got %v", body)
	}
}

func TestNearbyEnforcesListRule(t *testing.T) {
	f := setup(t)
	addPlace(t, f, "visible", 37.7700, -122.4700, true)
	addPlace(t, f, "hidden", 37.7710, -122.4710, false)

	col, _ := f.app.FindCollectionByNameOrId("places")
	rule := "listed = true"
	col.ListRule = &rule
	if err := f.app.Save(col); err != nil {
		t.Fatal(err)
	}

	_, body := f.get(t, Base+"/nearby/places?field=loc&lat=37.7694&lon=-122.4862&radius=50000")
	items, _ := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected the list rule to hide one record, got %v", body)
	}
	first, _ := items[0].(map[string]any)
	if first["name"] != "visible" {
		t.Fatalf("expected only the visible record, got %v", first["name"])
	}
}

func TestNearbyValidation(t *testing.T) {
	f := setup(t)
	addPlace(t, f, "p", 37.77, -122.47, true)

	cases := []struct {
		target string
		code   int
	}{
		{Base + "/nearby/places?lat=37.7&lon=-122.4", 400},            // missing field
		{Base + "/nearby/places?field=name&lat=37.7&lon=-122.4", 400}, // not a geo field
		{Base + "/nearby/places?field=loc&lat=abc&lon=-122.4", 400},   // bad lat
		{Base + "/nearby/places?field=loc&lat=37.7&lon=-122.4&radius=-5", 400},
		{Base + "/nearby/nope?field=loc&lat=37.7&lon=-122.4", 404},
	}
	for _, c := range cases {
		res, _ := f.get(t, c.target)
		if res.Code != c.code {
			t.Errorf("%s: expected %d, got %d", c.target, c.code, res.Code)
		}
	}
}

func TestNearbyLimit(t *testing.T) {
	f := setup(t)
	for i := 0; i < 5; i++ {
		addPlace(t, f, fmt.Sprintf("p%d", i), 37.77+float64(i)*0.001, -122.47, true)
	}
	_, body := f.get(t, Base+"/nearby/places?field=loc&lat=37.77&lon=-122.47&radius=50000&limit=3")
	items, _ := body["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("expected limit to cap results at 3, got %v", len(items))
	}
}

func TestNearbyHonorsLockedCollection(t *testing.T) {
	f := setup(t)
	col, err := f.app.FindCollectionByNameOrId("places")
	if err != nil {
		t.Fatal(err)
	}
	col.ListRule = nil
	if err := f.app.Save(col); err != nil {
		t.Fatal(err)
	}
	res, _ := f.get(t, Base+"/nearby/places?field=loc&lat=10&lon=10")
	if res.Code != 403 {
		t.Fatalf("locked list: got %d, want 403", res.Code)
	}
}

func TestNearbyHonorsHiddenField(t *testing.T) {
	f := setup(t)
	col, err := f.app.FindCollectionByNameOrId("places")
	if err != nil {
		t.Fatal(err)
	}
	col.Fields.GetByName("loc").(*core.GeoPointField).Hidden = true
	if err := f.app.Save(col); err != nil {
		t.Fatal(err)
	}
	res, _ := f.get(t, Base+"/nearby/places?field=loc&lat=10&lon=10")
	if res.Code != 400 {
		t.Fatalf("unavailable field: got %d, want 400", res.Code)
	}
}
