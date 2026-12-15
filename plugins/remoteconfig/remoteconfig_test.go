package remoteconfig

import (
	"encoding/json"
	"fmt"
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
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	supers, _ := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	su := core.NewRecord(supers)
	su.Set("email", "rc-admin@b.test")
	su.SetPassword("password123456")
	if err := app.Save(su); err != nil {
		t.Fatal(err)
	}
	at, _ := su.NewAuthToken()
	users, _ := app.FindCollectionByNameOrId("users")
	u := core.NewRecord(users)
	u.Set("email", "rc@b.test")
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

func TestConfigLifecycle(t *testing.T) {
	f := setup(t)
	// public read of a missing config
	code, _ := do(t, f, "GET", Base+"/config/checkout", "", nil)
	if code != 404 {
		t.Fatalf("missing: %d", code)
	}
	// create v1
	code, out := do(t, f, "PUT", Base+"/config/checkout", f.adminToken, map[string]any{
		"value": map[string]any{"button": "blue", "limit": 3},
	})
	if code != 200 || out["version"] != float64(1) {
		t.Fatalf("put v1: %d %v", code, out)
	}
	// update to v2
	code, out = do(t, f, "PUT", Base+"/config/checkout", f.adminToken, map[string]any{
		"value": map[string]any{"button": "green", "limit": 5},
	})
	if code != 200 || out["version"] != float64(2) {
		t.Fatalf("put v2: %d %v", code, out)
	}
	// public read shows v2, no auth needed
	code, out = do(t, f, "GET", Base+"/config/checkout", "", nil)
	if code != 200 || out["version"] != float64(2) {
		t.Fatalf("get: %d %v", code, out)
	}
	if out["value"].(map[string]any)["button"] != "green" {
		t.Fatalf("value: %v", out["value"])
	}
	// versions list
	code, out = do(t, f, "GET", Base+"/config/checkout/versions", f.adminToken, nil)
	if code != 200 || len(out["items"].([]any)) != 2 {
		t.Fatalf("versions: %d %v", code, out)
	}
	// rollback to v1 creates v3 with v1's value
	code, out = do(t, f, "POST", Base+"/config/checkout/rollback", f.adminToken, map[string]any{"version": 1})
	if code != 200 {
		t.Fatalf("rollback: %d %v", code, out)
	}
	code, out = do(t, f, "GET", Base+"/config/checkout", "", nil)
	if out["version"] != float64(3) || out["value"].(map[string]any)["button"] != "blue" {
		t.Fatalf("after rollback: %v", out)
	}
	// invalid inputs
	code, _ = do(t, f, "PUT", Base+"/config/BadName", f.adminToken, map[string]any{"value": 1})
	if code != 400 {
		t.Fatalf("bad name: %d", code)
	}
	code, _ = do(t, f, "PUT", Base+"/config/checkout", f.userToken, map[string]any{"value": 1})
	if code != 401 && code != 403 {
		t.Fatalf("user write: %d", code)
	}
}

func TestExperimentValidation(t *testing.T) {
	f := setup(t)
	for _, vs := range []any{
		[]map[string]any{{"key": "a", "weight": 50}},                             // one variant
		[]map[string]any{{"key": "a", "weight": 50}, {"key": "b", "weight": 40}}, // weights != 100
		[]map[string]any{{"key": "a", "weight": 50}, {"key": "a", "weight": 50}}, // duplicate key
		[]map[string]any{{"key": "a", "weight": 100}, {"key": "b", "weight": 10}, {"key": "c", "weight": 10}, {"key": "d", "weight": 10}, {"key": "e", "weight": 10}}, // five
	} {
		code, _ := do(t, f, "PUT", Base+"/experiment/exp1", f.adminToken, map[string]any{"variants": vs})
		if code != 400 {
			t.Fatalf("accepted %v", vs)
		}
	}
	code, out := do(t, f, "PUT", Base+"/experiment/exp1", f.adminToken, map[string]any{
		"variants": []map[string]any{
			{"key": "control", "weight": 50, "payload": map[string]any{"color": "blue"}},
			{"key": "test", "weight": 50, "payload": map[string]any{"color": "red"}},
		},
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	// draft experiments do not assign
	code, _ = do(t, f, "GET", Base+"/experiment/exp1/variant?distinctId=visitor-0001", "", nil)
	if code != 400 {
		t.Fatalf("draft assign: %d", code)
	}
}

func TestExperimentFlow(t *testing.T) {
	f := setup(t)
	do(t, f, "PUT", Base+"/experiment/checkout", f.adminToken, map[string]any{
		"variants": []map[string]any{
			{"key": "control", "weight": 50, "payload": map[string]any{"color": "blue"}},
			{"key": "test", "weight": 50, "payload": map[string]any{"color": "red"}},
		},
	})
	code, out := do(t, f, "PATCH", Base+"/experiment/checkout", f.adminToken, map[string]any{"status": "running"})
	if code != 200 {
		t.Fatalf("start: %d %v", code, out)
	}
	// assignment is sticky
	var first string
	for i := 0; i < 3; i++ {
		code, out = do(t, f, "GET", Base+"/experiment/checkout/variant?distinctId=visitor-0001", "", nil)
		if code != 200 {
			t.Fatalf("variant: %d %v", code, out)
		}
		v := out["variant"].(string)
		if first == "" {
			first = v
			if out["payload"].(map[string]any)["color"] == nil {
				t.Fatalf("payload missing: %v", out)
			}
		} else if v != first {
			t.Fatalf("visitor moved variants: %s then %s", first, v)
		}
	}
	// metrics need an assignment first
	code, _ = do(t, f, "POST", Base+"/experiment/checkout/event", "", map[string]any{"distinctId": "visitor-9999", "metric": "purchase"})
	if code != 400 {
		t.Fatalf("unassigned metric: %d", code)
	}
	// track metrics
	do(t, f, "GET", Base+"/experiment/checkout/variant?distinctId=visitor-0002", "", nil)
	for _, m := range []string{"view", "view", "purchase"} {
		code, out = do(t, f, "POST", Base+"/experiment/checkout/event", "", map[string]any{"distinctId": "visitor-0001", "metric": m})
		if code != 201 {
			t.Fatalf("track: %d %v", code, out)
		}
	}
	do(t, f, "POST", Base+"/experiment/checkout/event", "", map[string]any{"distinctId": "visitor-0002", "metric": "view"})

	// results
	code, out = do(t, f, "GET", Base+"/experiment/checkout/results", f.adminToken, nil)
	if code != 200 {
		t.Fatalf("results: %d", code)
	}
	var total, purchases int
	for _, v := range out["variants"].([]any) {
		vr := v.(map[string]any)
		total += int(vr["assigned"].(float64))
		if m := vr["distinctVisitors"].(map[string]any); m["purchase"] != nil {
			purchases += int(m["purchase"].(float64))
		}
	}
	if total != 2 || purchases != 1 {
		t.Fatalf("results: %v", out)
	}
	// distribution over many visitors is not degenerate
	seen := map[string]int{}
	for i := 0; i < 40; i++ {
		did := fmt.Sprintf("visitor-dist-%03d", i)
		_, out = do(t, f, "GET", Base+"/experiment/checkout/variant?distinctId="+did, "", nil)
		seen[out["variant"].(string)]++
	}
	if seen["control"] == 0 || seen["test"] == 0 {
		t.Fatalf("degenerate split: %v", seen)
	}
}

func TestExperimentAuthz(t *testing.T) {
	f := setup(t)
	code, _ := do(t, f, "GET", Base+"/experiments", f.userToken, nil)
	if code != 401 && code != 403 {
		t.Fatalf("user list: %d", code)
	}
	code, _ = do(t, f, "GET", Base+"/experiments", "", nil)
	if code != 401 && code != 403 {
		t.Fatalf("guest list: %d", code)
	}
}
