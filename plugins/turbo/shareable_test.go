package turbo

import (
	"net/http/httptest"
	"testing"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
	"github.com/segz7448/novabase/tools/types"
)

func TestSharableRule(t *testing.T) {
	for rule, expected := range map[string]bool{
		"":                         true,
		"owner = @request.auth.id": true,
		"@collection.members.user ?= @request.auth.id":           true,
		`@request.headers.x_share_key = "s3cret"`:                false,
		`owner = @request.auth.id || @request.headers.x_k = "v"`: false,
		`@request.context = "oauth2"`:                            false,
		"expires > @now":                                         false,
		"@collection.keys.value ?= @request.headers.x_share_key": false,
		`@request.query.token = token`:                           false,
	} {
		if got := sharableRule(&rule); got != expected {
			t.Errorf("sharableRule(%q) = %t, expected %t", rule, got, expected)
		}
	}
}

// Every way a request can make its answer its own must keep it out of the cache.
func TestSharableRequest(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	app.OnRecordsListRequest().UnbindAll()
	app.OnRecordViewRequest().UnbindAll()
	app.OnRecordEnrich().UnbindAll()

	collection := core.NewBaseCollection("shared")
	collection.ListRule = types.Pointer("")
	collection.ViewRule = types.Pointer(`@request.headers.x_key = "k"`)
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}

	const list = "GET /api/collections/{collection}/records"
	check := func(name, pattern, target string, expected bool) {
		t.Helper()
		e := &core.RequestEvent{App: app}
		e.Request = httptest.NewRequest("GET", target, nil)
		e.Request.Pattern = pattern
		e.Request.SetPathValue("collection", "shared")
		if _, _, got := sharable(e); got != expected {
			t.Errorf("%s: sharable = %t, expected %t", name, got, expected)
		}
	}

	url := "/api/collections/shared/records"
	check("public list", list, url, true)
	check("header view rule", list+"/{id}", url+"/abc", false)
	check("app route at a records path", "GET /api/collections/shared/records", url, false)
	check("expand", list, url+"?expand=owner", false)
	check("request filter", list, url+"?filter=%40request.headers.x%3D1", false)
	check("random sort", list, url+"?sort=@random", false)

	id := app.OnRecordEnrich().BindFunc(func(e *core.RecordEnrichEvent) error { return e.Next() })
	check("enrich hook", list, url, false)
	app.OnRecordEnrich().Unbind(id)

	app.OnRecordsListRequest().BindFunc(func(e *core.RecordsListRequestEvent) error { return e.Next() })
	check("list hook", list, url, false)
}
