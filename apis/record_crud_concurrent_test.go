package apis_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
	"github.com/segz7448/novabase/tools/filesystem"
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

// "field+" must add to the value stored at write time, not the one loaded.
func TestRecordUpdateModifierCountsConcurrentIncrement(t *testing.T) {
	scenario := tests.ApiScenario{
		Name:   "increment committed between load and save",
		Method: http.MethodPatch,
		URL:    "/api/collections/tally/records/tallyrecord0001",
		Body:   strings.NewReader(`{"n+":1}`),
		BeforeTestFunc: func(t testing.TB, app *tests.TestApp, e *core.ServeEvent) {
			c := core.NewBaseCollection("tally")
			open := ""
			c.UpdateRule, c.ViewRule = &open, &open
			c.Fields.Add(&core.NumberField{Name: "n"})
			if err := app.Save(c); err != nil {
				t.Fatal(err)
			}
			r := core.NewRecord(c)
			r.Id = "tallyrecord0001"
			if err := app.Save(r); err != nil {
				t.Fatal(err)
			}
			app.OnRecordUpdateRequest("tally").BindFunc(func(e *core.RecordRequestEvent) error {
				other, err := e.App.FindRecordById("tally", e.Record.Id)
				if err != nil {
					return err
				}
				other.Set("n+", 5)
				if err := e.App.Save(other); err != nil {
					return err
				}
				return e.Next()
			})
		},
		ExpectedStatus:  200,
		ExpectedContent: []string{`"n":6`},
	}
	scenario.Test(t)
}

// The update rule has to hold for the value actually written.
func TestRecordUpdateModifierRechecksRule(t *testing.T) {
	scenario := tests.ApiScenario{
		Name:   "increment committed between load and save",
		Method: http.MethodPatch,
		URL:    "/api/collections/tally/records/tallyrecord0001",
		Body:   strings.NewReader(`{"n+":1}`),
		BeforeTestFunc: func(t testing.TB, app *tests.TestApp, e *core.ServeEvent) {
			c := core.NewBaseCollection("tally")
			open := ""
			limit := "@request.body.n <= 3"
			c.UpdateRule, c.ViewRule = &limit, &open
			c.Fields.Add(&core.NumberField{Name: "n"})
			if err := app.Save(c); err != nil {
				t.Fatal(err)
			}
			r := core.NewRecord(c)
			r.Id = "tallyrecord0001"
			if err := app.Save(r); err != nil {
				t.Fatal(err)
			}
			app.OnRecordUpdateRequest("tally").BindFunc(func(e *core.RecordRequestEvent) error {
				other, err := e.App.FindRecordById("tally", e.Record.Id)
				if err != nil {
					return err
				}
				other.Set("n+", 5)
				if err := e.App.Save(other); err != nil {
					return err
				}
				return e.Next()
			})
		},
		ExpectedStatus:  404,
		ExpectedContent: []string{`"data":{}`},
	}
	scenario.Test(t)
}

// The API rule has to hold when the row is written, not only when it was read.
func TestRecordWriteRechecksRule(t *testing.T) {
	const url = "/api/collections/claim/records/claimrecord0001"

	setup := func(change func(app core.App) error, del bool) func(testing.TB, *tests.TestApp, *core.ServeEvent) {
		return func(t testing.TB, app *tests.TestApp, e *core.ServeEvent) {
			c := core.NewBaseCollection("claim")
			unclaimed := `owner = ""`
			c.UpdateRule, c.DeleteRule = &unclaimed, &unclaimed
			c.Fields.Add(&core.TextField{Name: "owner"})
			if err := app.Save(c); err != nil {
				t.Fatal(err)
			}
			r := core.NewRecord(c)
			r.Id = "claimrecord0001"
			if err := app.Save(r); err != nil {
				t.Fatal(err)
			}
			// runs after the handler passed the rule and before it writes
			hook := func(e *core.RecordRequestEvent) error {
				if err := change(e.App); err != nil {
					return err
				}
				return e.Next()
			}
			if del {
				app.OnRecordDeleteRequest("claim").BindFunc(hook)
			} else {
				app.OnRecordUpdateRequest("claim").BindFunc(hook)
			}
		}
	}

	claim := func(app core.App) error {
		r, err := app.FindRecordById("claim", "claimrecord0001")
		if err != nil {
			return err
		}
		r.Set("owner", "first")
		return app.Save(r)
	}
	remove := func(app core.App) error {
		r, err := app.FindRecordById("claim", "claimrecord0001")
		if err != nil {
			return err
		}
		return app.Delete(r)
	}
	stillFirst := func(t testing.TB, app *tests.TestApp, res *http.Response) {
		r, err := app.FindRecordById("claim", "claimrecord0001")
		if err != nil {
			t.Fatal(err)
		}
		if v := r.GetString("owner"); v != "first" {
			t.Fatalf("the rule was bypassed, owner=%q", v)
		}
	}

	scenarios := []tests.ApiScenario{
		{
			Name: "update of a record claimed meanwhile", Method: http.MethodPatch, URL: url,
			Body:           strings.NewReader(`{"owner":"second"}`),
			BeforeTestFunc: setup(claim, false), AfterTestFunc: stillFirst,
			ExpectedStatus: 404, ExpectedContent: []string{`"data":{}`},
		},
		{
			Name: "delete of a record claimed meanwhile", Method: http.MethodDelete, URL: url,
			BeforeTestFunc: setup(claim, true), AfterTestFunc: stillFirst,
			ExpectedStatus: 404, ExpectedContent: []string{`"data":{}`},
		},
		{
			Name: "update of a record deleted meanwhile", Method: http.MethodPatch, URL: url,
			Body:           strings.NewReader(`{"owner":"second"}`),
			BeforeTestFunc: setup(remove, false),
			ExpectedStatus: 404, ExpectedContent: []string{`"data":{}`},
		},
		{
			Name: "delete of a record deleted meanwhile", Method: http.MethodDelete, URL: url,
			BeforeTestFunc: setup(remove, true),
			ExpectedStatus: 404, ExpectedContent: []string{`"data":{}`},
		},
	}
	for _, s := range scenarios {
		s.Test(t)
	}
}

// Uploaded and removed files are merged with the list stored at write time.
func TestRecordUpdateMergesFileChanges(t *testing.T) {
	const url = "/api/collections/shelf/records/shelfrecord0001"

	upload := func(name string) *filesystem.File {
		f, err := filesystem.NewFileFromBytes([]byte("content"), name)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}

	// seeds "one" and "two"; with concurrent set, another writer removes "one"
	// and adds "three" after the handler has loaded the record
	setup := func(concurrent bool) func(testing.TB, *tests.TestApp, *core.ServeEvent) {
		return func(t testing.TB, app *tests.TestApp, e *core.ServeEvent) {
			c := core.NewBaseCollection("shelf")
			open := ""
			c.UpdateRule, c.ViewRule = &open, &open
			c.Fields.Add(&core.FileField{Name: "docs", MaxSelect: 10})
			if err := app.Save(c); err != nil {
				t.Fatal(err)
			}
			r := core.NewRecord(c)
			r.Id = "shelfrecord0001"
			r.Set("docs", []any{upload("one.txt"), upload("two.txt")})
			if err := app.Save(r); err != nil {
				t.Fatal(err)
			}
			if !concurrent {
				return
			}
			app.OnRecordUpdateRequest("shelf").BindFunc(func(e *core.RecordRequestEvent) error {
				other, err := e.App.FindRecordById("shelf", e.Record.Id)
				if err != nil {
					return err
				}
				names := other.GetStringSlice("docs")
				other.Set("docs-", names[0])
				other.Set("docs+", upload("three.txt"))
				if err := e.App.Save(other); err != nil {
					return err
				}
				return e.Next()
			})
		}
	}

	expect := func(prefixes ...string) func(testing.TB, *tests.TestApp, *http.Response) {
		return func(t testing.TB, app *tests.TestApp, res *http.Response) {
			r, err := app.FindRecordById("shelf", "shelfrecord0001")
			if err != nil {
				t.Fatal(err)
			}
			names := r.GetStringSlice("docs")
			if len(names) != len(prefixes) {
				t.Fatalf("expected %v, got %v", prefixes, names)
			}
			fsys, err := app.NewFilesystem()
			if err != nil {
				t.Fatal(err)
			}
			defer fsys.Close()
			for i, name := range names {
				if !strings.HasPrefix(name, prefixes[i]) {
					t.Fatalf("expected %v, got %v", prefixes, names)
				}
				if ok, _ := fsys.Exists(r.BaseFilesPath() + "/" + name); !ok {
					t.Fatalf("listed file %q is missing", name)
				}
			}
		}
	}

	for _, concurrent := range []bool{false, true} {
		body, mp, err := tests.MockMultipartData(nil, "docs+")
		if err != nil {
			t.Fatal(err)
		}
		expected := []string{"one", "two", "tmpfile"}
		if concurrent {
			expected = []string{"two", "three", "tmpfile"}
		}
		s := tests.ApiScenario{
			Name: "append upload, concurrent=" + strconv.FormatBool(concurrent), Method: http.MethodPatch, URL: url,
			Body:            body,
			Headers:         map[string]string{"content-type": mp.FormDataContentType()},
			BeforeTestFunc:  setup(concurrent),
			AfterTestFunc:   expect(expected...),
			ExpectedStatus:  200,
			ExpectedContent: []string{`"docs":[`},
		}
		s.Test(t)
	}

	body, mp, err := tests.MockMultipartData(map[string]string{"docs-": "missing.txt"}, "+docs")
	if err != nil {
		t.Fatal(err)
	}
	s := tests.ApiScenario{
		Name: "prepend upload over a concurrent change", Method: http.MethodPatch, URL: url,
		Body:            body,
		Headers:         map[string]string{"content-type": mp.FormDataContentType()},
		BeforeTestFunc:  setup(true),
		AfterTestFunc:   expect("tmpfile", "two", "three"),
		ExpectedStatus:  200,
		ExpectedContent: []string{`"docs":[`},
	}
	s.Test(t)
}
