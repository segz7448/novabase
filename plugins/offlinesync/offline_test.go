package offlinesync

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
)

func TestSliceAndTwoDeviceMerge(t *testing.T) {
	a, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer a.Cleanup()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(Register(a, "device_notes:owner,region,title,body,qty,done"))
	check(a.Bootstrap())
	c := core.NewBaseCollection("device_notes")
	c.Fields.Add(&core.TextField{Name: "owner"}, &core.TextField{Name: "region"}, &core.TextField{Name: "title"}, &core.TextField{Name: "body"}, &core.NumberField{Name: "qty"}, &core.BoolField{Name: "done"}, &core.TextField{Name: "hidden", Hidden: true})
	rule := "owner = @request.auth.id"
	c.ListRule = &rule
	c.ViewRule = &rule
	c.UpdateRule = &rule
	check(a.Save(c))
	users, err := a.FindCollectionByNameOrId("users")
	check(err)
	tokens, ids := make([]string, 2), make([]string, 2)
	for i := range tokens {
		u := core.NewRecord(users)
		u.SetEmail(fmt.Sprintf("slice-device-%d@example.test", i))
		u.SetPassword("local-test-password")
		check(a.Save(u))
		tokens[i], err = u.NewAuthToken()
		check(err)
		ids[i] = u.Id
	}
	create := func(i int, owner, region string) {
		r := core.NewRecord(c)
		r.Id = fmt.Sprintf("%015d", i)
		r.Set("owner", owner)
		r.Set("region", region)
		r.Set("title", "initial title")
		r.Set("body", "initial body")
		r.Set("qty", 2)
		r.Set("done", true)
		r.Set("hidden", "private marker")
		check(a.Save(r))
	}
	for i := range 53 {
		create(i+1, ids[0], "west")
	}
	create(54, ids[0], "east")
	create(55, ids[1], "west")
	r, err := apis.NewRouter(a)
	check(err)
	check(a.OnServe().Trigger(&core.ServeEvent{App: a, Router: r}))
	mux, err := r.BuildMux()
	check(err)
	fetch := func(token, method, path string, body any, want int) []byte {
		t.Helper()
		data, err := json.Marshal(body)
		check(err)
		req := httptest.NewRequest(method, path, bytes.NewReader(data))
		req.Header.Set("Authorization", token)
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, resp.Code, want, resp.Body.String())
		}
		return resp.Body.Bytes()
	}
	base := "/api/novabase/sync/device_notes"
	var page struct {
		Items []snapshot `json:"items"`
		Next  string     `json:"nextCursor"`
	}
	request := map[string]any{"field": "region", "equals": "west"}
	body := fetch(tokens[0], http.MethodPost, base+"/slice", request, 200)
	check(json.Unmarshal(body, &page))
	if len(page.Items) != 50 || page.Next == "" || strings.Contains(string(body), "private marker") {
		t.Fatal("first slice was not a bounded authorized page")
	}
	row := page.Items[0]
	cursor := page.Next
	request["cursor"] = cursor
	check(json.Unmarshal(fetch(tokens[0], http.MethodPost, base+"/slice", request, 200), &page))
	if len(page.Items) != 3 || page.Next != "" {
		t.Fatalf("slice page two: %v", page)
	}
	fetch(tokens[1], http.MethodPost, base+"/slice", request, 400)
	request["equals"] = "east"
	fetch(tokens[0], http.MethodPost, base+"/slice", request, 400)
	check(json.Unmarshal(fetch(tokens[1], http.MethodPost, base+"/slice", map[string]any{"field": "done", "equals": true}, 200), &page))
	if len(page.Items) != 1 || page.Items[0].ID != "000000000000055" {
		t.Fatal("bool selector or access scope was ignored")
	}
	check(json.Unmarshal(fetch(tokens[1], http.MethodPost, base+"/slice", map[string]any{"field": "qty", "equals": 2}, 200), &page))
	if len(page.Items) != 1 || page.Items[0].ID != "000000000000055" {
		t.Fatal("number selector or access scope was ignored")
	}
	fetch(tokens[0], http.MethodPost, base+"/slice", map[string]any{"field": "hidden", "equals": "private marker"}, 400)
	path := base + "/" + row.ID
	patch := func(token string, rev string, vals, prior map[string]any, want int) snapshot {
		var got snapshot
		check(json.Unmarshal(fetch(token, http.MethodPatch, path, map[string]any{"revision": rev, "changes": vals, "baseValues": prior}, want), &got))
		return got
	}
	patch(tokens[0], row.Revision, map[string]any{"title": "phone title"}, nil, 200)
	group := map[string]any{"id": "first-reconnect-request-1", "operations": []changeOperation{{Collection: "device_notes", ID: row.ID, Kind: "update", Revision: row.Revision, Values: map[string]any{"body": "laptop body"}, BaseValues: map[string]any{"body": row.Values["body"]}}}}
	fetch(tokens[0], http.MethodPost, "/api/novabase/sync/change-sets", group, 200)
	replay := fetch(tokens[0], http.MethodPost, "/api/novabase/sync/change-sets", group, 200)
	if !strings.Contains(string(replay), `"replayed":true`) {
		t.Fatal("lost-response replay was not recognized")
	}
	conflict := patch(tokens[0], row.Revision, map[string]any{"title": "competing title"}, map[string]any{"title": row.Values["title"]}, 409)
	if conflict.Values["title"] != "phone title" || conflict.Values["body"] != "laptop body" {
		t.Fatalf("wrong merge: %v", conflict)
	}
	patch(tokens[1], row.Revision, map[string]any{"title": "denied"}, map[string]any{"title": "phone title"}, 404)
}
