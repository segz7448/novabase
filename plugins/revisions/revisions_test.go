package revisions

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

	col := core.NewCollection("base", "pages")
	col.Fields.Add(
		&core.TextField{Name: "title", Required: true},
		&core.TextField{Name: "body"},
	)
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}

	supers, _ := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	su := core.NewRecord(supers)
	su.Set("email", "rev-admin@b.test")
	su.SetPassword("password123456")
	if err := app.Save(su); err != nil {
		t.Fatal(err)
	}
	at, _ := su.NewAuthToken()
	users, _ := app.FindCollectionByNameOrId("users")
	u := core.NewRecord(users)
	u.Set("email", "rev@b.test")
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

func enableHistory(t *testing.T, f *fixture) {
	t.Helper()
	if code, _ := do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": "pages"}); code != 201 {
		t.Fatalf("rule: %d", code)
	}
}

func createPage(t *testing.T, f *fixture, title, body string) string {
	t.Helper()
	code, out := do(t, f, "POST", "/api/collections/pages/records", f.adminToken, map[string]any{"title": title, "body": body})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	return out["id"].(string)
}

func TestHistoryAndRestore(t *testing.T) {
	f := setup(t)
	enableHistory(t, f)
	id := createPage(t, f, "Version one", "body 1")
	do(t, f, "PATCH", "/api/collections/pages/records/"+id, f.adminToken, map[string]any{"body": "body 2"})
	do(t, f, "PATCH", "/api/collections/pages/records/"+id, f.adminToken, map[string]any{"body": "body 3"})

	code, out := do(t, f, "GET", Base+"/history/pages/"+id, f.adminToken, nil)
	if code != 200 {
		t.Fatalf("history: %d", code)
	}
	items := out["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("history items: %v", items)
	}
	// newest first: v3 update, v2 update, v1 create
	last := items[0].(map[string]any)
	if last["version"] != float64(3) || last["op"] != "update" || last["data"].(map[string]any)["body"] != "body 3" {
		t.Fatalf("v3: %v", last)
	}
	// restore v1
	code, out = do(t, f, "POST", Base+"/restore/pages/"+id+"/1", f.adminToken, nil)
	if code != 200 {
		t.Fatalf("restore: %d %v", code, out)
	}
	rec, err := f.app.FindRecordById("pages", id)
	if err != nil || rec.GetString("body") != "body 1" {
		t.Fatalf("restored: %v %v", rec.GetString("body"), err)
	}
	// the restore itself is recorded
	_, out = do(t, f, "GET", Base+"/history/pages/"+id, f.adminToken, nil)
	if len(out["items"].([]any)) != 4 {
		t.Fatalf("history after restore: %v", len(out["items"].([]any)))
	}
}

func TestRestoreDeletedRecord(t *testing.T) {
	f := setup(t)
	enableHistory(t, f)
	id := createPage(t, f, "Doomed", "bye")
	if code, _ := do(t, f, "DELETE", "/api/collections/pages/records/"+id, f.adminToken, nil); code != 204 {
		t.Fatal("delete")
	}
	// the delete itself was snapshotted
	code, out := do(t, f, "GET", Base+"/history/pages/"+id, f.adminToken, nil)
	if code != 200 || len(out["items"].([]any)) != 2 {
		t.Fatalf("history: %d %v", code, out)
	}
	if out["items"].([]any)[0].(map[string]any)["op"] != "delete" {
		t.Fatalf("last op: %v", out["items"].([]any)[0])
	}
	// restore brings it back under the same id
	code, _ = do(t, f, "POST", Base+"/restore/pages/"+id+"/1", f.adminToken, nil)
	if code != 200 {
		t.Fatalf("restore: %d", code)
	}
	rec, err := f.app.FindRecordById("pages", id)
	if err != nil || rec.GetString("title") != "Doomed" {
		t.Fatalf("restored: %v", err)
	}
}

func TestHistoryOptIn(t *testing.T) {
	f := setup(t)
	// without a rule nothing is recorded
	id := createPage(t, f, "No history", "x")
	code, out := do(t, f, "GET", Base+"/history/pages/"+id, f.adminToken, nil)
	if code != 200 || len(out["items"].([]any)) != 0 {
		t.Fatalf("recorded without rule: %v", out)
	}
}

func TestHistoryCap(t *testing.T) {
	f := setup(t)
	enableHistory(t, f)
	id := createPage(t, f, "Capped", "0")
	for i := 1; i <= keepPer+3; i++ {
		do(t, f, "PATCH", "/api/collections/pages/records/"+id, f.adminToken, map[string]any{"body": fmt.Sprint(i)})
	}
	var n int
	if err := f.app.DB().Select("count(*)").From(revTable).Row(&n); err != nil || n != keepPer {
		t.Fatalf("revisions: %d %v", n, err)
	}
}

func TestDraftPublishNewRecord(t *testing.T) {
	f := setup(t)
	// save a draft; the live collection stays untouched
	code, out := do(t, f, "PUT", Base+"/drafts/pages/new", f.adminToken, map[string]any{
		"data": map[string]any{"title": "Draft page", "body": "not ready"},
	})
	if code != 200 || out["id"] == nil {
		t.Fatalf("draft: %d %v", code, out)
	}
	draftID := out["id"].(string)
	var n int
	_ = f.app.DB().Select("count(*)").From("pages").Row(&n)
	if n != 0 {
		t.Fatalf("draft leaked into live collection")
	}
	// list shows it
	code, out = do(t, f, "GET", Base+"/drafts/pages", f.adminToken, nil)
	if code != 200 || len(out["items"].([]any)) != 1 {
		t.Fatalf("list: %d %v", code, out)
	}
	// publish creates the live record and removes the draft
	code, out = do(t, f, "POST", Base+"/drafts/pages/"+draftID+"/publish", f.adminToken, nil)
	if code != 200 || out["published"] == nil {
		t.Fatalf("publish: %d %v", code, out)
	}
	rec, err := f.app.FindRecordById("pages", out["published"].(string))
	if err != nil || rec.GetString("title") != "Draft page" {
		t.Fatalf("published: %v", err)
	}
	code, out = do(t, f, "GET", Base+"/drafts/pages", f.adminToken, nil)
	if len(out["items"].([]any)) != 0 {
		t.Fatal("draft not consumed")
	}
}

func TestDraftPublishUpdate(t *testing.T) {
	f := setup(t)
	id := createPage(t, f, "Live page", "live body")
	// an update draft targets the existing record
	code, out := do(t, f, "PUT", Base+"/drafts/pages/new", f.adminToken, map[string]any{
		"record": id,
		"data":   map[string]any{"title": "Live page", "body": "rewritten but hidden"},
	})
	if code != 200 {
		t.Fatalf("draft: %d %v", code, out)
	}
	// the live record is unchanged
	rec, _ := f.app.FindRecordById("pages", id)
	if rec.GetString("body") != "live body" {
		t.Fatal("draft changed the live record")
	}
	// invalid: draft for a missing record
	code, _ = do(t, f, "PUT", Base+"/drafts/pages/new", f.adminToken, map[string]any{
		"record": "missingrecord15", "data": map[string]any{"title": "x"},
	})
	if code != 400 {
		t.Fatalf("missing target: %d", code)
	}
	// publishing with a missing required field fails cleanly
	code, out = do(t, f, "PUT", Base+"/drafts/pages/new", f.adminToken, map[string]any{
		"data": map[string]any{"body": "no title"},
	})
	if code != 200 {
		t.Fatal(out)
	}
	draftID := out["id"].(string)
	code, out = do(t, f, "POST", Base+"/drafts/pages/"+draftID+"/publish", f.adminToken, nil)
	if code != 400 {
		t.Fatalf("invalid publish: %d %v", code, out)
	}
}

func TestAuthz(t *testing.T) {
	f := setup(t)
	code, _ := do(t, f, "GET", Base+"/rules", f.userToken, nil)
	if code != 401 && code != 403 {
		t.Fatalf("user rules: %d", code)
	}
	code, _ = do(t, f, "GET", Base+"/drafts/pages", "", nil)
	if code != 401 && code != 403 {
		t.Fatalf("guest drafts: %d", code)
	}
}
