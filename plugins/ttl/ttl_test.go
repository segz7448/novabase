package ttl

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

type fixture struct {
	app        *novabase.NovaBase
	h          http.Handler
	adminToken string
	userToken  string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })

	col := core.NewCollection("base", "sessions")
	col.Fields.Add(
		&core.TextField{Name: "token", Required: true},
		&core.DateField{Name: "expires"},
	)
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}

	supers, _ := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	su := core.NewRecord(supers)
	su.Set("email", "ttl-admin@b.test")
	su.SetPassword("password123456")
	if err := app.Save(su); err != nil {
		t.Fatal(err)
	}
	at, _ := su.NewAuthToken()
	users, _ := app.FindCollectionByNameOrId("users")
	u := core.NewRecord(users)
	u.Set("email", "ttl@b.test")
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
	return &fixture{app: app, h: h, adminToken: at, userToken: ut}
}

func addRecord(t *testing.T, f *fixture, token string, expires time.Time) {
	t.Helper()
	col, _ := f.app.FindCollectionByNameOrId("sessions")
	r := core.NewRecord(col)
	r.Set("token", token)
	r.Set("expires", expires.UTC().Format("2006-01-02 15:04:05.000Z"))
	if err := f.app.Save(r); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, f *fixture) int {
	t.Helper()
	var n int
	if err := f.app.DB().Select("count(*)").From("sessions").Row(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func do(t *testing.T, f *fixture, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = strings.NewReader(string(raw))
	}
	req := httptest.NewRequest(method, path, reader)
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

func TestSweepRemovesExpired(t *testing.T) {
	f := setup(t)
	addRecord(t, f, "expired-1", time.Now().Add(-time.Hour))
	addRecord(t, f, "expired-2", time.Now().Add(-time.Minute))
	addRecord(t, f, "fresh", time.Now().Add(time.Hour))
	addRecord(t, f, "no-expiry", time.Now()) // overwritten below with empty
	// empty expiry must be kept
	col, _ := f.app.FindCollectionByNameOrId("sessions")
	r, _ := f.app.FindFirstRecordByFilter("sessions", "token='no-expiry'")
	r.Set("expires", "")
	if err := f.app.Save(r); err != nil {
		t.Fatal(err)
	}
	_ = col

	code, out := do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": "sessions", "field": "expires"})
	if code != 201 {
		t.Fatalf("put rule: %d %v", code, out)
	}
	// the create call sweeps immediately
	swept := out["swept"].(map[string]any)
	if swept["sessions:expires"] != float64(2) {
		t.Fatalf("swept: %v", swept)
	}
	if n := count(t, f); n != 2 {
		t.Fatalf("remaining: %d", n)
	}
	// a fresh sweep finds nothing
	removed := Sweep(f.app)
	if len(removed) != 0 {
		t.Fatalf("second sweep: %v", removed)
	}
	// records expire as time passes
	addRecord(t, f, "about-to", time.Now().Add(-time.Second))
	removed = Sweep(f.app)
	if removed["sessions:expires"] != 1 || count(t, f) != 2 {
		t.Fatalf("late sweep: %v count %d", removed, count(t, f))
	}
}

func TestRuleValidation(t *testing.T) {
	f := setup(t)
	// non-date field rejected
	code, _ := do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": "sessions", "field": "token"})
	if code != 400 {
		t.Fatalf("text field: %d", code)
	}
	// unknown collection
	code, _ = do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": "nope", "field": "expires"})
	if code != 400 {
		t.Fatalf("unknown collection: %d", code)
	}
	// superusers collection refused
	code, _ = do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": "_superusers", "field": "created"})
	if code != 400 {
		t.Fatalf("superusers: %d", code)
	}
	// non-superuser rejected
	code, _ = do(t, f, "PUT", Base+"/rules", f.userToken, map[string]string{"collection": "sessions", "field": "expires"})
	if code != 401 && code != 403 {
		t.Fatalf("user rule: %d", code)
	}
}

func TestRuleListAndDelete(t *testing.T) {
	f := setup(t)
	if code, _ := do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": "sessions", "field": "expires"}); code != 201 {
		t.Fatalf("put: %d", code)
	}
	code, out := do(t, f, "GET", Base+"/rules", f.adminToken, nil)
	if code != 200 || len(out["items"].([]any)) != 1 {
		t.Fatalf("list: %d %v", code, out)
	}
	code, _ = do(t, f, "DELETE", Base+"/rules", f.adminToken, map[string]string{"collection": "sessions", "field": "expires"})
	if code != 204 {
		t.Fatalf("delete: %d", code)
	}
	// without a rule nothing sweeps
	addRecord(t, f, "expired", time.Now().Add(-time.Hour))
	if removed := Sweep(f.app); len(removed) != 0 || count(t, f) != 1 {
		t.Fatalf("swept without rule: %v", removed)
	}
	code, _ = do(t, f, "DELETE", Base+"/rules", f.adminToken, map[string]string{"collection": "sessions", "field": "expires"})
	if code != 404 {
		t.Fatalf("second delete: %d", code)
	}
}

func TestManualSweepEndpoint(t *testing.T) {
	f := setup(t)
	addRecord(t, f, "expired", time.Now().Add(-time.Hour))
	if code, _ := do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": "sessions", "field": "expires"}); code != 201 {
		t.Fatal("rule")
	}
	addRecord(t, f, "expired-2", time.Now().Add(-time.Minute))
	code, out := do(t, f, "POST", Base+"/sweep", f.adminToken, nil)
	if code != 200 {
		t.Fatalf("sweep: %d", code)
	}
	if out["swept"].(map[string]any)["sessions:expires"] != float64(1) {
		t.Fatalf("swept: %v", out)
	}
}
