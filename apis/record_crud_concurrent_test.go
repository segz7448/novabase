package apis_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
)

// A PATCH must not write back columns it did not change: another request, or a
// synced peer, may have committed them after the record was loaded.
func TestRecordUpdateKeepsConcurrentlyCommittedFields(t *testing.T) {
	scenario := tests.ApiScenario{
		Name:   "field committed between load and save",
		Method: http.MethodPatch,
		URL:    "/api/collections/pair/records/pairrecord00001",
		Body:   strings.NewReader(`{"left":"from this request"}`),
		BeforeTestFunc: func(t testing.TB, app *tests.TestApp, e *core.ServeEvent) {
			c := core.NewBaseCollection("pair")
			open := ""
			c.UpdateRule, c.ViewRule = &open, &open
			c.Fields.Add(&core.TextField{Name: "left"}, &core.TextField{Name: "right"})
			if err := app.Save(c); err != nil {
				t.Fatal(err)
			}
			r := core.NewRecord(c)
			r.Id = "pairrecord00001"
			if err := app.Save(r); err != nil {
				t.Fatal(err)
			}
			// runs after the handler loaded the record and before it writes
			app.OnRecordUpdateRequest("pair").BindFunc(func(e *core.RecordRequestEvent) error {
				other, err := e.App.FindRecordById("pair", e.Record.Id)
				if err != nil {
					return err
				}
				other.Set("right", "from another writer")
				if err := e.App.Save(other); err != nil {
					return err
				}
				return e.Next()
			})
		},
		AfterTestFunc: func(t testing.TB, app *tests.TestApp, res *http.Response) {
			r, err := app.FindRecordById("pair", "pairrecord00001")
			if err != nil {
				t.Fatal(err)
			}
			if r.GetString("left") != "from this request" || r.GetString("right") != "from another writer" {
				t.Fatalf("lost a committed write: left=%q right=%q", r.GetString("left"), r.GetString("right"))
			}
		},
		ExpectedStatus:  200,
		ExpectedContent: []string{`"left":"from this request"`},
	}
	scenario.Test(t)
}
