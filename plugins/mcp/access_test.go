package mcp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/apikeys"
)

func TestMCPTenantRecordRules(t *testing.T) {
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	apikeys.MustRegister(app, apikeys.Config{})
	MustRegister(app, app.RootCmd)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	newAuth := func(collection, email string) (*core.Record, string) {
		t.Helper()
		col, err := app.FindCollectionByNameOrId(collection)
		if err != nil {
			t.Fatal(err)
		}
		r := core.NewRecord(col)
		r.SetEmail(email)
		r.SetPassword("fixture-password-59842")
		if err := app.Save(r); err != nil {
			t.Fatal(err)
		}
		token, err := r.NewAuthToken()
		if err != nil {
			t.Fatal(err)
		}
		return r, token
	}
	_, admin := newAuth(core.CollectionNameSuperusers, "admin@example.test")
	a, tokenA := newAuth("users", "tenant-a@example.test")
	b, _ := newAuth("users", "tenant-b@example.test")
	col := core.NewBaseCollection("tenant_notes")
	col.Fields.Add(&core.TextField{Name: "owner", Required: true}, &core.TextField{Name: "note"}, &core.TextField{Name: "internal", Hidden: true})
	rule := "@request.auth.id != '' && owner = @request.auth.id"
	updateRule := rule + " && @request.body.owner:changed = false"
	col.ListRule, col.ViewRule, col.CreateRule, col.UpdateRule, col.DeleteRule = &rule, &rule, &rule, &updateRule, &rule
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	newRow := func(owner, note string) *core.Record {
		t.Helper()
		record := core.NewRecord(col)
		record.Set("owner", owner)
		record.Set("note", note)
		record.Set("internal", "internal-fixture-do-not-return")
		if err := app.Save(record); err != nil {
			t.Fatal(err)
		}
		return record
	}
	own, other := newRow(a.Id, "tenant-a-row"), newRow(b.Id, "tenant-b-row")
	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: r}); err != nil {
		t.Fatal(err)
	}
	server, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	post := func(path, token, key string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", token)
		}
		if key != "" {
			req.Header.Set(apikeys.Header, key)
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		return res
	}
	keyRes := post("/api/novabase/keys", admin, "", map[string]any{"name": "server fixture", "scopes": "mcp:read,mcp:write", "collections": col.Name})
	if keyRes.Code < 200 || keyRes.Code > 299 {
		t.Fatalf("could not set up key: %d %s", keyRes.Code, keyRes.Body.String())
	}
	var info struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(keyRes.Body.Bytes(), &info); err != nil || info.Key == "" {
		t.Fatal("empty fixture key", err)
	}
	invalidKey := post("/api/novabase/keys", admin, "", map[string]any{"name": "missing allowlist", "scopes": "mcp:read"})
	if invalidKey.Code != http.StatusBadRequest {
		t.Fatal("MCP key without allowlist accepted")
	}
	call := func(token, name string, args map[string]any, wantErr bool) string {
		t.Helper()
		res := post("/api/novabase/mcp", token, info.Key, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		var out struct {
			Error  *rpcErr `json:"error"`
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || (out.Error != nil || out.Result.IsError) != wantErr {
			t.Fatalf("%s: unexpected response: %s", name, res.Body.String())
		}
		if len(out.Result.Content) == 0 {
			return ""
		}
		return out.Result.Content[0].Text
	}
	args := func(id string) map[string]any { return map[string]any{"collection": col.Name, "id": id} }
	call("", "list_records", args(""), true)
	call(admin, "list_records", args(""), true)
	call(tokenA, "get_record", map[string]any{"collection": "_superusers", "id": own.Id}, true)
	call(tokenA, "run_command", nil, true)
	got := call(tokenA, "list_records", map[string]any{"collection": col.Id}, false)
	if !strings.Contains(got, "tenant-a-row") || strings.Contains(got, "tenant-b-row") || strings.Contains(got, "internal-fixture") {
		t.Fatal("list returned data outside of the fixture identity")
	}
	got = call(tokenA, "count_records", args(""), false)
	if !strings.Contains(got, `"count": 1`) {
		t.Fatalf("wrong per-tenant count: %s", got)
	}
	call(tokenA, "get_record", args(own.Id), false)
	call(tokenA, "get_record", args(other.Id), true)
	call(tokenA, "delete_record", args(other.Id), true)
	call(tokenA, "update_record", map[string]any{"collection": col.Name, "id": other.Id, "data": map[string]any{"note": "fixture update"}}, true)
	call(tokenA, "update_record", map[string]any{"collection": col.Name, "id": own.Id, "data": map[string]any{"owner": b.Id}}, true)
	call(tokenA, "update_record", map[string]any{"collection": col.Name, "id": own.Id, "data": map[string]any{"note": "fixture update"}}, false)
	call(tokenA, "create_record", map[string]any{"collection": col.Name, "data": map[string]any{"owner": b.Id, "note": "fixture create"}}, true)
	call(tokenA, "create_record", map[string]any{"collection": col.Name, "data": map[string]any{"owner": a.Id, "note": "fixture create"}}, false)
	call(tokenA, "delete_record", args(own.Id), false)
	otherAfter, err := app.FindRecordById(col, other.Id)
	if err != nil || otherAfter.GetString("note") != "tenant-b-row" {
		t.Fatal("other tenant record changed", err)
	}
}
