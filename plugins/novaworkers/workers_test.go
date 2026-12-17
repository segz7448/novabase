package novaworkers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/queues"
)

func testApp(t *testing.T, enable bool) (*novabase.NovaBase, http.Handler) {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	queues.MustRegister(app)
	// Keep the real queue schema and enqueue function without starting the
	// legacy queue polling loop, which otherwise outlives this test app.
	app.OnServe().UnbindAll()
	Register(app, enable)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	app.Settings().Logs.MaxDays = 0
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	router.GET("/{path...}", func(e *core.RequestEvent) error { return e.NotFoundError("static fallback", nil) })
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: router}); err != nil {
		t.Fatal(err)
	}
	handler, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	return app, handler
}

func token(t *testing.T, app core.App, col, email string) (string, string) {
	t.Helper()
	collection, err := app.FindCollectionByNameOrId(col)
	if err != nil {
		t.Fatal(err)
	}
	u := core.NewRecord(collection)
	u.SetEmail(email)
	u.SetPassword("test-password-123456")
	if err := app.Save(u); err != nil {
		t.Fatal(err)
	}
	token, err := u.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	return token, collection.Id
}

func request(router http.Handler, method, path, auth string, obj any, headers map[string]string) *httptest.ResponseRecorder {
	var raw []byte
	if obj != nil {
		raw, _ = json.Marshal(obj)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(raw))
	if len(raw) > 0 {
		r.Header.Set("Content-Type", "application/json")
	}
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	for key, value := range headers {
		r.Header.Set(key, value)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	return w
}

func check(t *testing.T, w *httptest.ResponseRecorder, code int, contains string) {
	t.Helper()
	if w.Code != code || !strings.Contains(w.Body.String(), contains) {
		t.Fatalf("want %d containing %q; got %d %s", code, contains, w.Code, w.Body.String())
	}
}

func setup(t *testing.T, router http.Handler, auth, name string, conf Config, source string) {
	t.Helper()
	base := AdminBase + "/" + name
	check(t, request(router, "PUT", base, auth, map[string]any{"revision": 0, "config": conf}, nil), 201, `"revision":1`)
	check(t, request(router, "POST", base+"/releases", auth, map[string]string{"source": source, "label": "first"}, nil), 201, `"version":1`)
	check(t, request(router, "POST", base+"/deploy", auth, map[string]int{"revision": 1, "primary": 1}, nil), 200, `"primary":1`)
}

func TestDefaultOffAndAdminAuth(t *testing.T) {
	app, router := testApp(t, false)
	su, _ := token(t, app, core.CollectionNameSuperusers, "super@example.test")
	check(t, request(router, "GET", AdminBase, "", nil, nil), 401, "")
	check(t, request(router, "GET", AdminBase, su, nil, nil), 200, `"executionEnabled":false`)
	setup(t, router, su, "sample", Config{Access: "public", Routes: []Route{{"GET", "/"}}}, `exports.fetch = () => ({status:200,body:"working"});`)
	check(t, request(router, "GET", WorkerBase+"/sample", "", nil, nil), 404, "")
}

func TestWorkersAndRollouts(t *testing.T) {
	app, router := testApp(t, true)
	su, _ := token(t, app, core.CollectionNameSuperusers, "super@example.test")
	w := AdminBase + "/cart"
	c := Config{Access: "public", Routes: []Route{{"GET", "/checkout"}, {"POST", "/items/*"}}, Bindings: []Binding{{Name: "DB", Kind: "sqlite"}, {Name: "Files", Kind: "storage"}}}
	setup(t, router, su, "cart", c, `
		exports.fetch = (r,e) => {
		  if (r.method === 'POST') {
		    e.DB.put('cart',r.body);
		    e.Files.put('greeting','aGVsbG8=');
		    if (r.body.error) throw new Error('private-text');
		  }
		  return {status:200,body:{value:e.DB.get('cart') ?? null, file:e.Files.get('greeting') ?? null, scoped: typeof require === 'undefined' && typeof fetch === 'undefined' && typeof process === 'undefined' && typeof $app === 'undefined'}};
		};`)
	run := WorkerBase + "/cart"
	check(t, request(router, "GET", run+"/checkout", "", nil, nil), 200, `"scoped":true`)
	check(t, request(router, "GET", run+"/unknown", "", nil, nil), 404, "")
	check(t, request(router, "GET", run+"/items/item", "", nil, nil), 404, "")
	check(t, request(router, "POST", run+"/items/item", "", map[string]any{"count": 1}, nil), 200, `"file":"aGVsbG8="`)
	bad := request(router, "POST", run+"/items/item", "", map[string]any{"error": true}, nil)
	check(t, bad, 500, "Worker invocation failed")
	if strings.Contains(bad.Body.String(), "private-text") {
		t.Fatal("worker error leaked")
	}
	check(t, request(router, "GET", run+"/checkout", "", nil, nil), 200, `"count":1`)
	check(t, request(router, "POST", w+"/releases", su, map[string]string{"source": "exports.fetch = ("}, nil), 400, "did not compile")
	check(t, request(router, "POST", w+"/releases", su, map[string]string{"source": `exports.fetch = () => ({status:200,body:"canary"});`}, nil), 201, `"version":2`)
	check(t, request(router, "POST", w+"/deploy", su, map[string]int{"revision": 1, "primary": 1, "canary": 2, "percent": 20}, nil), 409, "")
	check(t, request(router, "POST", w+"/deploy", su, map[string]int{"revision": 2, "primary": 1, "canary": 2, "percent": 20}, nil), 200, `"percent":20`)
	versions := map[string]int{}
	for i := 0; i < 100; i++ {
		hdr := map[string]string{"X-Nova-Client": fmt.Sprintf("test-%03d", i)}
		res := request(router, "GET", run+"/checkout", "", nil, hdr)
		check(t, res, 200, "")
		v := res.Header().Get("X-Nova-Worker-Version")
		versions[v]++
		if v != request(router, "GET", run+"/checkout", "", nil, hdr).Header().Get("X-Nova-Worker-Version") {
			t.Fatal("unstable assignment")
		}
		if res.Header().Get("Cache-Control") != "no-store" || res.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatal("missing response boundary")
		}
	}
	if versions["1"] <= 50 || versions["2"] < 5 || versions["2"] > 50 {
		t.Fatalf("unexpected assignment: %v", versions)
	}
	check(t, request(router, "POST", w+"/deploy", su, map[string]int{"revision": 3, "primary": 2}, nil), 200, `"primary":2`)
	check(t, request(router, "GET", run+"/checkout", "", nil, nil), 200, `"canary"`)
	check(t, request(router, "POST", w+"/rollback", su, map[string]int{"revision": 4, "deploymentRevision": 2}, nil), 200, `"primary":1`)
	check(t, request(router, "GET", run+"/checkout", "", nil, nil), 200, `"count":1`)
	check(t, request(router, "GET", w, su, nil, nil), 200, `"action":"rollback:2"`)
	setup(t, router, su, "unrelated", c, `exports.fetch = (r,e) => ({status:200,body:e.DB.get('cart') ?? 'isolated'});`)
	check(t, request(router, "GET", WorkerBase+"/unrelated/checkout", "", nil, nil), 200, `"isolated"`)
	setup(t, router, su, "bounded", c, `exports.fetch = () => { while(true) {} };`)
	check(t, request(router, "GET", WorkerBase+"/bounded/checkout", "", nil, nil), 504, "timed out")
	setup(t, router, su, "readonly", c, `exports.fetch = (r,e) => {try {e.DB.put('x',1)} catch(e) {}; return {status:200,body:'unsafe'};};`)
	check(t, request(router, "GET", WorkerBase+"/readonly/checkout", "", nil, nil), 500, "failed")
}

func TestRoomConcurrencyAndScopedQueue(t *testing.T) {
	app, router := testApp(t, true)
	su, _ := token(t, app, core.CollectionNameSuperusers, "super@example.test")
	member, users := token(t, app, "users", "member@example.test")
	other, _ := token(t, app, "users", "other@example.test")
	c, err := app.FindCollectionByNameOrId(queues.QueuesCollection)
	if err != nil {
		t.Fatal(err)
	}
	q := core.NewRecord(c)
	q.Set("name", "walkthrough")
	q.Set("handler_type", "pull")
	if err := app.Save(q); err != nil {
		t.Fatal(err)
	}
	conf := Config{Access: "authenticated", AuthCollection: users, Rooms: "shared", Bindings: []Binding{{Name: "Jobs", Kind: "queue", QueueID: q.Id}}}
	source := `exports.room = (input, env, previous) => {
		const n = (previous ?? 0) + 1;
		if (input.command === 'enqueue' || input.command === 'abort') env.Jobs.enqueue({count:n});
		if (input.command === 'abort') throw new Error('abort transaction');
		return {state:n,result:n};
	};`
	setup(t, router, su, "room-app", conf, source)
	path := RoomBase + "/room-app/lobby/commands"
	command := map[string]any{"id": "first", "command": "enqueue", "expectedRevision": 0}
	check(t, request(router, "POST", path, "", command, nil), 404, "")
	check(t, request(router, "POST", path, su, command, nil), 404, "")
	check(t, request(router, "POST", path, member, command, nil), 200, `"revision":1`)
	repeat := request(router, "POST", path, member, command, nil)
	check(t, repeat, 200, `"revision":1`)
	if repeat.Header().Get("X-Nova-Room-Replayed") != "true" {
		t.Fatal("expected replay")
	}
	check(t, request(router, "POST", path, member, map[string]any{"id": "first", "command": "changed"}, nil), 409, "already used")
	check(t, request(router, "POST", path, member, map[string]any{"id": "abort", "command": "abort"}, nil), 500, "failed")
	jobs, err := app.FindRecordsByFilter(queues.JobsCollection, `queue = "walkthrough"`, "", 0, 0)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("expected exactly one job, got %d, %v", len(jobs), err)
	}
	check(t, request(router, "POST", path, other, command, nil), 409, "revision changed")
	const count = 12
	var wg sync.WaitGroup
	responses := make(chan *httptest.ResponseRecorder, count)
	for i := 0; i < count; i++ {
		wg.Go(func() {
			responses <- request(router, "POST", path, member, map[string]any{"id": fmt.Sprintf("update-%d", i), "command": "inc"}, nil)
		})
	}
	wg.Wait()
	close(responses)
	seen := map[int]bool{}
	for w := range responses {
		check(t, w, 200, "")
		var response commandResponse
		_ = json.Unmarshal(w.Body.Bytes(), &response)
		if seen[response.Revision] || response.Revision < 2 || response.Revision > 1+count {
			t.Fatalf("unordered/duplicate commit: %s", w.Body.String())
		}
		seen[response.Revision] = true
	}
	check(t, request(router, "GET", AdminBase+"/room-app/rooms", su, nil, nil), 200, `"revision":13`)
	// Rebuilding HTTP routes doesn't recreate SQLite state.
	check(t, request(router, "POST", path, other, map[string]any{"id": "shared", "command": "inc"}, nil), 200, `"result":14`)
	conf.Rooms = "private"
	setup(t, router, su, "private", conf, source)
	private := RoomBase + "/private/lobby/commands"
	check(t, request(router, "POST", private, member, map[string]any{"id": "same", "command": "inc"}, nil), 200, `"result":1`)
	check(t, request(router, "POST", private, other, map[string]any{"id": "same", "command": "inc"}, nil), 200, `"result":1`)
}
