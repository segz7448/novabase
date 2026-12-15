package crash

import (
	"encoding/json"
	"fmt"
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
	user       *core.Record
	userToken  string
	adminToken string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	u := core.NewRecord(users)
	u.Set("email", "crash@b.test")
	u.SetPassword("password123456")
	if err := app.Save(u); err != nil {
		t.Fatal(err)
	}
	ut, _ := u.NewAuthToken()
	supers, _ := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	su := core.NewRecord(supers)
	su.Set("email", "crash-admin@b.test")
	su.SetPassword("password123456")
	if err := app.Save(su); err != nil {
		t.Fatal(err)
	}
	at, _ := su.NewAuthToken()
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
	return &fixture{app: app, h: h, user: u, userToken: ut, adminToken: at}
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

func report(t *testing.T, f *fixture, token, message, stack string) map[string]any {
	t.Helper()
	code, out := do(t, f, "POST", Base+"/report", token, map[string]any{
		"message": message, "stack": stack, "app": "shop", "version": "1.2.0", "url": "/cart",
	})
	if code != 201 {
		t.Fatalf("report: %d %v", code, out)
	}
	return out
}

func TestReportGroupsAndCounts(t *testing.T) {
	f := setup(t)
	stack := "TypeError: x is null\n    at render (app.js:10:5)\n    at mount (app.js:20:1)"
	r1 := report(t, f, "", "Cannot read properties of null (reading 'id')", stack)
	r2 := report(t, f, "", "Cannot read properties of null (reading 'id')", stack)
	if r1["group"] != r2["group"] {
		t.Fatalf("same crash split into two groups: %v vs %v", r1["group"], r2["group"])
	}
	r3 := report(t, f, "", "A different bug", stack)
	if r3["group"] == r1["group"] {
		t.Fatal("different message grouped together")
	}
	// numbers and ids normalize into the same group
	r4 := report(t, f, "", "Cannot read properties of null (reading 'id')", "TypeError: x is null\n    at render (app.js:99:42)\n    at mount (app.js:88:7)")
	if r4["group"] != r1["group"] {
		t.Fatal("line numbers broke grouping")
	}
	code, out := do(t, f, "GET", Base+"/groups", f.adminToken, nil)
	if code != 200 {
		t.Fatalf("groups: %d", code)
	}
	items := out["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("groups: %v", items)
	}
	for _, it := range items {
		g := it.(map[string]any)
		if g["message"] == "Cannot read properties of null (reading 'id')" && g["count"] != float64(3) {
			t.Fatalf("count: %v", g)
		}
	}
}

func TestReporterRecordedWhenAuthed(t *testing.T) {
	f := setup(t)
	report(t, f, f.userToken, "authed crash", "at a (b.js:1:1)")
	code, out := do(t, f, "GET", Base+"/groups?limit=1", f.adminToken, nil)
	if code != 200 {
		t.Fatalf("groups: %d", code)
	}
	gid := out["items"].([]any)[0].(map[string]any)["id"].(string)
	code, out = do(t, f, "GET", Base+"/groups/"+gid, f.adminToken, nil)
	if code != 200 {
		t.Fatalf("group: %d", code)
	}
	ev := out["events"].([]any)[0].(map[string]any)
	if ev["reporter"] != f.user.Id {
		t.Fatalf("reporter: %v", ev)
	}
	// guests report too, without a reporter
	report(t, f, "", "guest crash", "at a (b.js:1:1)")
	code, out = do(t, f, "GET", Base+"/groups?limit=10", f.adminToken, nil)
	var gid2 string
	for _, it := range out["items"].([]any) {
		g := it.(map[string]any)
		if g["message"] == "guest crash" {
			gid2 = g["id"].(string)
		}
	}
	if gid2 == "" {
		t.Fatalf("guest group missing: %v", out)
	}
	_, out = do(t, f, "GET", Base+"/groups/"+gid2, f.adminToken, nil)
	ev = out["events"].([]any)[0].(map[string]any)
	if ev["reporter"] != "" {
		t.Fatalf("guest reporter: %v", ev)
	}
}

func TestResolveReopenAndDelete(t *testing.T) {
	f := setup(t)
	r := report(t, f, "", "flaky bug", "at a (b.js:1:1)")
	gid := r["group"].(string)
	code, out := do(t, f, "PATCH", Base+"/groups/"+gid, f.adminToken, map[string]any{"status": "resolved"})
	if code != 200 || out["status"] != "resolved" {
		t.Fatalf("resolve: %d %v", code, out)
	}
	// a new occurrence reopens the group
	report(t, f, "", "flaky bug", "at a (b.js:1:1)")
	_, out = do(t, f, "GET", Base+"/groups/"+gid, f.adminToken, nil)
	if out["group"].(map[string]any)["status"] != "open" {
		t.Fatalf("did not reopen: %v", out)
	}
	code, _ = do(t, f, "DELETE", Base+"/groups/"+gid, f.adminToken, nil)
	if code != 204 {
		t.Fatalf("delete: %d", code)
	}
	code, _ = do(t, f, "GET", Base+"/groups/"+gid, f.adminToken, nil)
	if code != 404 {
		t.Fatalf("deleted group still readable: %d", code)
	}
}

func TestValidationAndAuthz(t *testing.T) {
	f := setup(t)
	for _, body := range []map[string]any{
		{"message": ""},
		{"message": strings.Repeat("x", 501)},
		{"message": "ok", "kind": "BAD KIND"},
		{"message": "ok", "data": json.RawMessage(`[1]`)},
	} {
		code, _ := do(t, f, "POST", Base+"/report", "", body)
		if code != 400 {
			t.Fatalf("accepted %v", body)
		}
	}
	// admin APIs need a superuser
	code, _ := do(t, f, "GET", Base+"/groups", "", nil)
	if code != 401 && code != 403 {
		t.Fatalf("guest groups: %d", code)
	}
	code, _ = do(t, f, "GET", Base+"/groups", f.userToken, nil)
	if code != 401 && code != 403 {
		t.Fatalf("user groups: %d", code)
	}
}

func TestRetentionCap(t *testing.T) {
	f := setup(t)
	stack := "at a (b.js:1:1)"
	for i := 0; i < keepEvents+5; i++ {
		if _, _, err := Report(f.app, reportInput{Message: "same crash", Stack: stack}, "", "127.0.0.1"); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := f.app.DB().Select("count(*)").From(eventsTable).Row(&n); err != nil {
		t.Fatal(err)
	}
	if n != keepEvents {
		t.Fatalf("events: %d, want %d", n, keepEvents)
	}
	var count int64
	if err := f.app.DB().Select("count").From(groupsTable).Row(&count); err != nil || count != int64(keepEvents+5) {
		t.Fatalf("group count: %d %v", count, err)
	}
}

func TestSweepResolved(t *testing.T) {
	f := setup(t)
	r := report(t, f, "", "old resolved", "at a (b.js:1:1)")
	gid := r["group"].(string)
	old := time.Now().AddDate(0, 0, -(resolvedSweepDays + 1)).UnixMilli()
	if _, err := f.app.DB().NewQuery("UPDATE " + groupsTable + " SET status='resolved',last_seen={:old} WHERE id={:id}").Bind(map[string]any{"old": old, "id": gid}).Execute(); err != nil {
		t.Fatal(err)
	}
	report(t, f, "", "still open", "at a (b.js:1:1)")
	sweep(f.app)
	var n int
	if err := f.app.DB().Select("count(*)").From(groupsTable).Row(&n); err != nil || n != 1 {
		t.Fatalf("groups after sweep: %d %v", n, err)
	}
}

func TestRateLimit(t *testing.T) {
	limited := &ipLimiter{hits: map[string][]int64{}}
	for i := 0; i < reportRate; i++ {
		if !limited.allow("1.2.3.4") {
			t.Fatalf("blocked at %d", i)
		}
	}
	if limited.allow("1.2.3.4") {
		t.Fatal("not blocked after cap")
	}
	if !limited.allow("5.6.7.8") {
		t.Fatal("other ip blocked")
	}
}

func TestReportViaHTTPRateLimited(t *testing.T) {
	f := setup(t)
	_ = f
	var last int
	for i := 0; i < reportRate+2; i++ {
		code, _ := do(t, f, "POST", Base+"/report", "", map[string]any{"message": fmt.Sprintf("m%d", i)})
		last = code
	}
	if last != 429 {
		t.Fatalf("rate limit: %d", last)
	}
}
