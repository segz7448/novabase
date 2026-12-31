package apis_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
)

func versionApp(t *testing.T) (*tests.TestApp, func(method, url, body, ifMatch string) *httptest.ResponseRecorder, string) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	col := core.NewBaseCollection("counters")
	col.Fields.Add(&core.NumberField{Name: "n"}, &core.TextField{Name: "secret", Hidden: true})
	open := ""
	col.ViewRule, col.UpdateRule, col.DeleteRule = &open, &open, &open
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	rec := core.NewRecord(col)
	rec.Set("n", 0)
	rec.Set("secret", "a")
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, url, body, ifMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if ifMatch != "" {
			req.Header.Set("If-Match", ifMatch)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	return app, do, rec.Id
}

func TestRecordIfMatch(t *testing.T) {
	app, do, id := versionApp(t)
	url := "/api/collections/counters/records/" + id

	if do("GET", url, "", "").Header().Get("ETag") != "" {
		t.Fatal("a plain read must not compute a version")
	}
	read := url + "?etag=1"

	first := do("GET", read, "", "").Header().Get("ETag")
	if len(first) != 34 || do("GET", read, "", "").Header().Get("ETag") != first {
		t.Fatalf("unstable ETag %q", first)
	}

	ok := do("PATCH", url, `{"n":1}`, first)
	second := ok.Header().Get("ETag")
	if ok.Code != 200 || second == "" || second == first || do("GET", read, "", "").Header().Get("ETag") != second {
		t.Fatalf("guarded update %d %q %s", ok.Code, second, ok.Body)
	}
	if w := do("PATCH", url, `{"n":9}`, first); w.Code != http.StatusPreconditionFailed {
		t.Fatalf("stale update %d %s", w.Code, w.Body)
	}
	if w := do("DELETE", url, "", first); w.Code != http.StatusPreconditionFailed {
		t.Fatalf("stale delete %d %s", w.Code, w.Body)
	}

	// a change to a hidden column is still a change
	rec, err := app.FindRecordById("counters", id)
	if err != nil {
		t.Fatal(err)
	}
	rec.Set("secret", "b")
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	if w := do("PATCH", url, `{"n":9}`, second); w.Code != http.StatusPreconditionFailed {
		t.Fatalf("hidden change missed %d", w.Code)
	}

	// no header keeps last write wins, and * only requires existence
	if w := do("PATCH", url, `{"n":2}`, ""); w.Code != 200 || w.Header().Get("ETag") != "" {
		t.Fatalf("plain update %d", w.Code)
	}
	if w := do("DELETE", url, "", "*"); w.Code != 204 {
		t.Fatalf("delete * %d %s", w.Code, w.Body)
	}
}

// Every writer increments from the value it read. Without conflict detection
// increments are lost; with it each one retries until it lands.
func TestRecordIfMatchNoLostUpdates(t *testing.T) {
	app, do, id := versionApp(t)
	url := "/api/collections/counters/records/" + id
	const writers, each = 8, 10
	var wg sync.WaitGroup
	var conflicts atomic.Int64
	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for done := 0; done < each; {
				read := do("GET", url+"?etag=1", "", "")
				var body struct{ N int }
				if err := json.Unmarshal(read.Body.Bytes(), &body); err != nil {
					t.Error(err)
					return
				}
				w := do("PATCH", url, fmt.Sprintf(`{"n":%d}`, body.N+1), read.Header().Get("ETag"))
				switch w.Code {
				case 200:
					done++
				case http.StatusPreconditionFailed:
					conflicts.Add(1)
				default:
					t.Errorf("unexpected %d %s", w.Code, w.Body)
					return
				}
			}
		}()
	}
	wg.Wait()
	rec, err := app.FindRecordById("counters", id)
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.GetInt("n"); got != writers*each {
		t.Fatalf("lost updates: %d of %d", got, writers*each)
	}
	t.Logf("%d writes applied, %d conflicts detected and retried", writers*each, conflicts.Load())
}

// A batch of guarded writes is an all or nothing optimistic transaction.
func TestBatchIfMatchIsAtomic(t *testing.T) {
	app, do, id := versionApp(t)
	app.Settings().Batch.Enabled = true
	app.Settings().Batch.MaxRequests = 10
	col, _ := app.FindCollectionByNameOrId("counters")
	other := core.NewRecord(col)
	if err := app.Save(other); err != nil {
		t.Fatal(err)
	}
	version := func(rid string) string {
		return do("GET", "/api/collections/counters/records/"+rid+"?etag=1", "", "").Header().Get("ETag")
	}
	batch := func(a, b string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{"requests": []any{
			map[string]any{"method": "PATCH", "url": "/api/collections/counters/records/" + id, "headers": map[string]string{"If-Match": a}, "body": map[string]any{"n": 5}},
			map[string]any{"method": "PATCH", "url": "/api/collections/counters/records/" + other.Id, "headers": map[string]string{"If-Match": b}, "body": map[string]any{"n": 5}},
		}})
		return do("POST", "/api/batch", string(raw), "")
	}
	// a header on the batch itself is not inherited by its requests
	plain, _ := json.Marshal(map[string]any{"requests": []any{
		map[string]any{"method": "PATCH", "url": "/api/collections/counters/records/" + other.Id, "body": map[string]any{"n": 1}},
	}})
	if w := do("POST", "/api/batch", string(plain), `"unrelated"`); w.Code != 200 {
		t.Fatalf("inherited If-Match %d %s", w.Code, w.Body)
	}
	a, b := version(id), version(other.Id)
	if w := batch(a, `"stale"`); w.Code != 400 || !strings.Contains(w.Body.String(), "412") {
		t.Fatalf("conflicting batch %d %s", w.Code, w.Body)
	}
	if version(id) != a {
		t.Fatal("first write of a conflicting batch was not rolled back")
	}
	if w := batch(a, b); w.Code != 200 {
		t.Fatalf("clean batch %d %s", w.Code, w.Body)
	}
}
