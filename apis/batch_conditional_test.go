package apis_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
)

type batchFixture struct {
	app     *tests.TestApp
	mux     http.Handler
	success []string
	failed  []string
}

func newBatchFixture(t *testing.T) *batchFixture {
	app, _ := tests.NewTestApp()
	app.Settings().Batch.Enabled = true
	app.Settings().Batch.MaxRequests = 10

	rule := ""
	c := core.NewBaseCollection("steps")
	c.CreateRule, c.UpdateRule = &rule, &rule
	c.Fields.Add(&core.TextField{Name: "title", Required: true}, &core.NumberField{Name: "number", AutoNumber: true})
	if err := app.Save(c); err != nil {
		t.Fatal(err)
	}

	f := &batchFixture{app: app}
	app.OnRecordAfterCreateSuccess("steps").BindFunc(func(e *core.RecordEvent) error {
		f.success = append(f.success, e.Record.GetString("title"))
		return e.Next()
	})
	app.OnRecordAfterCreateError("steps").BindFunc(func(e *core.RecordErrorEvent) error {
		f.failed = append(f.failed, e.Record.GetString("title"))
		return e.Next()
	})
	// fails after its row was already inserted
	app.OnRecordCreateExecute("steps").BindFunc(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if e.Record.GetString("title") == "late-failure" {
			return apis.NewBadRequestError("late", nil)
		}
		return nil
	})

	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	f.mux, err = router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func step(title, extra string) string {
	return `{"method":"POST","url":"/api/collections/steps/records","body":{"title":"` + title + `"}` + extra + `}`
}

type batchResult struct {
	Status  int            `json:"status"`
	Skipped bool           `json:"skipped"`
	Body    map[string]any `json:"body"`
}

func (f *batchFixture) send(t *testing.T, wantStatus int, steps ...string) []batchResult {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/batch", strings.NewReader(`{"requests":[`+strings.Join(steps, ",")+`]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("status %d, want %d: %s", rec.Code, wantStatus, rec.Body)
	}
	var out []batchResult
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func (f *batchFixture) titles(t *testing.T) string {
	t.Helper()
	var out []string
	if err := f.app.DB().NewQuery("SELECT title || ':' || number FROM steps ORDER BY number").Column(&out); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, " ")
}

func TestBatchConditions(t *testing.T) {
	f := newBatchFixture(t)
	defer f.app.Cleanup()

	out := f.send(t, 200,
		step("order", ""),
		step("lines", `,"when":{"ok":[0]}`),
		step("fallback", `,"when":{"failed":[0]}`),
		step("after-skip", `,"when":{"ok":[2]}`),
		step("after-skip-failed", `,"when":{"failed":[2]}`),
	)
	want := []bool{false, false, true, true, true}
	for i, r := range out {
		if r.Skipped != want[i] || (r.Skipped && r.Status != 424) || (!r.Skipped && r.Status != 200) {
			t.Fatalf("step %d: %+v", i, r)
		}
	}
	if got := f.titles(t); got != "order:1 lines:2" {
		t.Fatal(got)
	}
}

func TestBatchContinueOnError(t *testing.T) {
	f := newBatchFixture(t)
	defer f.app.Cleanup()

	out := f.send(t, 200,
		step("kept", ""),
		step("late-failure", `,"onError":"continue"`),
		step("skipped", `,"when":{"ok":[1]}`),
		step("fallback", `,"when":{"failed":[1],"ok":[0]}`),
		step("", `,"onError":"continue"`),
		step("last", ""),
	)
	statuses := []int{200, 400, 424, 200, 400, 200}
	for i, r := range out {
		if r.Status != statuses[i] {
			t.Fatalf("step %d: %+v", i, r)
		}
	}
	// the failed steps left no row and used up no number
	if got := f.titles(t); got != "kept:1 fallback:2 last:3" {
		t.Fatal(got)
	}
	if got := strings.Join(f.success, ","); got != "kept,fallback,last" {
		t.Fatalf("success events: %s", got)
	}
	if !strings.Contains(strings.Join(f.failed, ","), "late-failure") {
		t.Fatalf("error events: %v", f.failed)
	}
}

func TestBatchConditionalStaysAllOrNothing(t *testing.T) {
	f := newBatchFixture(t)
	defer f.app.Cleanup()

	f.send(t, 400,
		step("one", ""),
		step("late-failure", `,"onError":"continue"`),
		step("two", `,"when":{"failed":[1]}`),
		step("", ""), // aborting step
	)
	if got := f.titles(t); got != "" {
		t.Fatal("expected a full rollback, got " + got)
	}
	if len(f.success) != 0 {
		t.Fatalf("success events after rollback: %v", f.success)
	}
	f.send(t, 200, step("fresh", ""))
	if got := f.titles(t); got != "fresh:1" {
		t.Fatal(got)
	}
}

func TestBatchConditionValidation(t *testing.T) {
	f := newBatchFixture(t)
	defer f.app.Cleanup()

	for _, extra := range []string{
		`,"when":{"ok":[0]}`,      // itself
		`,"when":{"ok":[1]}`,      // later
		`,"when":{"failed":[-1]}`, // negative
		`,"when":{"okk":[0]}`,     // typo must never run unconditionally
		`,"when":{}`,
		`,"onError":"ignore"`,
	} {
		f.send(t, 400, step("x", extra), step("y", ""))
	}
	if got := f.titles(t); got != "" {
		t.Fatal(got)
	}
}
