package imports

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

type fixture struct {
	app        *novabase.NovaBase
	h          http.Handler
	adminToken string
	userToken  string
	col        *core.Collection
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })

	col := core.NewCollection("base", "products")
	col.Fields.Add(
		&core.TextField{Name: "title", Required: true},
		&core.NumberField{Name: "price"},
		&core.BoolField{Name: "active"},
		&core.EmailField{Name: "contact"},
	)
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}

	supers, _ := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	su := core.NewRecord(supers)
	su.Set("email", "import-admin@b.test")
	su.SetPassword("password123456")
	if err := app.Save(su); err != nil {
		t.Fatal(err)
	}
	at, _ := su.NewAuthToken()
	users, _ := app.FindCollectionByNameOrId("users")
	u := core.NewRecord(users)
	u.Set("email", "import@b.test")
	u.SetPassword("password123456")
	if err := app.Save(u); err != nil {
		t.Fatal(err)
	}
	ut, _ := u.NewAuthToken()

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
	return &fixture{app: app, h: h, adminToken: at, userToken: ut, col: col}
}

func post(t *testing.T, f *fixture, token string, body any) (int, map[string]any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = strings.NewReader(string(raw))
	}
	req := httptest.NewRequest("POST", Base+"/products", reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

func count(t *testing.T, f *fixture) int {
	t.Helper()
	var n int
	if err := f.app.DB().Select("count(*)").From("products").Row(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCSVImportAutoMap(t *testing.T) {
	f := setup(t)
	csvData := "title,price,active,contact\nChair,49.5,true,shop@b.test\nTable,120,false,\n"
	code, out := post(t, f, f.adminToken, map[string]any{"format": "csv", "data": csvData})
	if code != 200 {
		t.Fatalf("import: %d %v", code, out)
	}
	if out["imported"] != float64(2) || out["failed"] != float64(0) {
		t.Fatalf("result: %v", out)
	}
	if n := count(t, f); n != 2 {
		t.Fatalf("rows: %d", n)
	}
	// the number field was typed, not stored as text
	rec, err := f.app.FindFirstRecordByFilter("products", "title='Chair'")
	if err != nil {
		t.Fatal(err)
	}
	if rec.GetFloat("price") != 49.5 || !rec.GetBool("active") {
		t.Fatalf("types: price=%v active=%v", rec.Get("price"), rec.Get("active"))
	}
}

func TestAbortRollsBack(t *testing.T) {
	f := setup(t)
	csvData := "title,contact\nGood,good@b.test\nBad,not-an-email\n"
	code, out := post(t, f, f.adminToken, map[string]any{"format": "csv", "data": csvData, "onError": "abort"})
	if code != 200 {
		t.Fatalf("import: %d %v", code, out)
	}
	if out["imported"] != float64(0) || out["failed"] != float64(1) {
		t.Fatalf("result: %v", out)
	}
	if n := count(t, f); n != 0 {
		t.Fatalf("abort left %d rows", n)
	}
	errs := out["errors"].([]any)
	if len(errs) != 1 || errs[0].(map[string]any)["row"] != float64(2) {
		t.Fatalf("errors: %v", errs)
	}
}

func TestSkipMode(t *testing.T) {
	f := setup(t)
	csvData := "title,contact\nGood,good@b.test\nBad,not-an-email\nAlso Good,also@b.test\n"
	code, out := post(t, f, f.adminToken, map[string]any{"format": "csv", "data": csvData, "onError": "skip"})
	if code != 200 {
		t.Fatalf("import: %d", code)
	}
	if out["imported"] != float64(2) || out["failed"] != float64(1) {
		t.Fatalf("result: %v", out)
	}
	if n := count(t, f); n != 2 {
		t.Fatalf("skip imported %d rows", n)
	}
}

func TestDryRun(t *testing.T) {
	f := setup(t)
	csvData := "title,price\nChair,10\nTable,20\n"
	code, out := post(t, f, f.adminToken, map[string]any{"format": "csv", "data": csvData, "dryRun": true})
	if code != 200 {
		t.Fatalf("import: %d", code)
	}
	if out["dryRun"] != true || out["imported"] != float64(2) {
		t.Fatalf("result: %v", out)
	}
	if n := count(t, f); n != 0 {
		t.Fatalf("dry run wrote %d rows", n)
	}
}

func TestJSONImportSparseRows(t *testing.T) {
	f := setup(t)
	data := `[{"title":"A","price":5},{"title":"B","active":true,"price":7}]`
	code, out := post(t, f, f.adminToken, map[string]any{"format": "json", "data": data})
	if code != 200 {
		t.Fatalf("import: %d %v", code, out)
	}
	if out["imported"] != float64(2) {
		t.Fatalf("result: %v", out)
	}
	rec, err := f.app.FindFirstRecordByFilter("products", "title='B'")
	if err != nil {
		t.Fatal(err)
	}
	if !rec.GetBool("active") || rec.GetFloat("price") != 7 {
		t.Fatalf("row B: %v %v", rec.Get("active"), rec.Get("price"))
	}
}

func TestMappingAndUnmapped(t *testing.T) {
	f := setup(t)
	csvData := "Product Name,ignored,Cost\nChair,junk,10\n"
	code, out := post(t, f, f.adminToken, map[string]any{
		"format": "csv",
		"data":   csvData,
		"mapping": map[string]string{
			"Product Name": "title",
			"ignored":      "",
			"Cost":         "price",
		},
	})
	if code != 200 {
		t.Fatalf("import: %d %v", code, out)
	}
	if out["imported"] != float64(1) {
		t.Fatalf("result: %v", out)
	}
	rec, err := f.app.FindFirstRecordByFilter("products", "title='Chair'")
	if err != nil {
		t.Fatal(err)
	}
	if rec.GetFloat("price") != 10 {
		t.Fatalf("price: %v", rec.Get("price"))
	}
}

func TestValidationAndAuthz(t *testing.T) {
	f := setup(t)
	// missing required title fails
	code, out := post(t, f, f.adminToken, map[string]any{"format": "csv", "data": "price\n10\n", "onError": "skip"})
	if code != 200 || out["failed"] != float64(1) {
		t.Fatalf("required: %d %v", code, out)
	}
	// bad inputs
	code, _ = post(t, f, f.adminToken, map[string]any{"format": "json", "data": `{"not":"array"}`})
	if code != 400 {
		t.Fatalf("bad json: %d", code)
	}
	code, _ = post(t, f, f.adminToken, map[string]any{"format": "csv", "data": ""})
	if code != 400 {
		t.Fatalf("empty: %d", code)
	}
	// unknown collection
	req := httptest.NewRequest("POST", Base+"/nope", strings.NewReader(`{"format":"csv","data":"a\n1"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", f.adminToken)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("unknown collection: %d", rec.Code)
	}
	// non-superuser cannot import
	code, _ = post(t, f, f.userToken, map[string]any{"format": "csv", "data": "title\nx\n"})
	if code != 401 && code != 403 {
		t.Fatalf("user import: %d", code)
	}
}
