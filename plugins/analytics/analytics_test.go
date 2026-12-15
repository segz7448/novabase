package analytics

import (
	"encoding/json"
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
	users, _ := app.FindCollectionByNameOrId("users")
	u := core.NewRecord(users)
	u.Set("email", "an@b.test")
	u.SetPassword("password123456")
	if err := app.Save(u); err != nil {
		t.Fatal(err)
	}
	ut, _ := u.NewAuthToken()
	supers, _ := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	su := core.NewRecord(supers)
	su.Set("email", "an-admin@b.test")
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

func track(t *testing.T, f *fixture, did, event, url string) {
	t.Helper()
	if err := Track(f.app, eventInput{Event: event, DID: did, URL: url}, ""); err != nil {
		t.Fatal(err)
	}
}

func TestTrackValidation(t *testing.T) {
	f := setup(t)
	for _, in := range []eventInput{
		{Event: "1bad", DID: "visitor-00000001"},
		{Event: "ok", DID: "short"},
		{Event: "ok", DID: "visitor-00000001", URL: strings.Repeat("x", 301)},
		{Event: "ok", DID: "visitor-00000001", Props: json.RawMessage(`[1]`)},
	} {
		if err := Track(f.app, in, ""); err == nil {
			t.Fatalf("accepted %+v", in)
		}
	}
	if err := Track(f.app, eventInput{Event: "page.view", DID: "visitor-00000001"}, ""); err != nil {
		t.Fatal(err)
	}
}

func TestOverview(t *testing.T) {
	f := setup(t)
	track(t, f, "visitor-aaaaaaa1", "page.view", "/home")
	track(t, f, "visitor-aaaaaaa1", "page.view", "/pricing")
	track(t, f, "visitor-bbbbbbb2", "page.view", "/home")
	track(t, f, "visitor-bbbbbbb2", "signup.start", "/signup")
	code, out := do(t, f, "GET", Base+"/overview?days=7", f.adminToken, nil)
	if code != 200 {
		t.Fatalf("overview: %d", code)
	}
	if out["visitors"] != float64(2) {
		t.Fatalf("visitors: %v", out)
	}
	days := out["days"].([]any)
	if len(days) != 1 {
		t.Fatalf("days: %v", days)
	}
	day := days[0].(map[string]any)
	if day["events"] != float64(4) || day["visitors"] != float64(2) {
		t.Fatalf("day: %v", day)
	}
	top := out["topEvents"].([]any)
	if top[0].(map[string]any)["name"] != "page.view" || top[0].(map[string]any)["events"] != float64(3) {
		t.Fatalf("topEvents: %v", top)
	}
	pages := out["topPages"].([]any)
	if pages[0].(map[string]any)["name"] != "/home" || pages[0].(map[string]any)["visitors"] != float64(2) {
		t.Fatalf("topPages: %v", pages)
	}
}

func TestFunnelOrdered(t *testing.T) {
	f := setup(t)
	// visitor 1: view -> signup -> pay, in order
	track(t, f, "visitor-aaaaaaa1", "view", "/")
	track(t, f, "visitor-aaaaaaa1", "signup", "/signup")
	track(t, f, "visitor-aaaaaaa1", "pay", "/pay")
	// visitor 2: view -> signup only
	track(t, f, "visitor-bbbbbbb2", "view", "/")
	track(t, f, "visitor-bbbbbbb2", "signup", "/signup")
	// visitor 3: pay before view (out of order) plus a lone view
	track(t, f, "visitor-ccccccc3", "pay", "/pay")
	track(t, f, "visitor-ccccccc3", "view", "/")
	// visitor 4: view only
	track(t, f, "visitor-ddddddd4", "view", "/")
	code, out := do(t, f, "POST", Base+"/funnel", f.adminToken, map[string]any{
		"steps": []string{"view", "signup", "pay"}, "days": 7,
	})
	if code != 200 {
		t.Fatalf("funnel: %d %v", code, out)
	}
	steps := out["steps"].([]any)
	if len(steps) != 3 {
		t.Fatalf("steps: %v", steps)
	}
	if steps[0].(map[string]any)["visitors"] != float64(4) {
		t.Fatalf("step1: %v", steps[0])
	}
	if steps[1].(map[string]any)["visitors"] != float64(2) {
		t.Fatalf("step2: %v", steps[1])
	}
	// visitor 3 paid before viewing, so only visitor 1 completes
	if steps[2].(map[string]any)["visitors"] != float64(1) {
		t.Fatalf("step3: %v", steps[2])
	}
}

func TestRetention(t *testing.T) {
	f := setup(t)
	now := time.Now().UTC()
	weekday := (int(now.Weekday()) + 6) % 7
	thisWeek := time.Date(now.Year(), now.Month(), now.Day()-weekday, 0, 0, 0, 0, time.UTC)
	lastWeek := thisWeek.AddDate(0, 0, -7)
	trackAt := func(did, event string, at time.Time) {
		p := map[string]any{"event": event, "did": did, "uid": "", "url": "", "props": "{}", "now": at.UnixMilli()}
		if _, err := f.app.DB().NewQuery("INSERT INTO " + table + "(event,did,uid,url,props,created) VALUES({:event},{:did},{:uid},{:url},{:props},{:now})").Bind(p).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	trackAt("visitor-aaaaaaa1", "page.view", lastWeek.Add(time.Hour))
	trackAt("visitor-aaaaaaa1", "page.view", thisWeek.Add(time.Hour))
	trackAt("visitor-bbbbbbb2", "page.view", lastWeek.Add(2*time.Hour))
	trackAt("visitor-ccccccc3", "page.view", thisWeek.Add(time.Hour))
	code, out := do(t, f, "GET", Base+"/retention?weeks=2", f.adminToken, nil)
	if code != 200 {
		t.Fatalf("retention: %d", code)
	}
	cohorts := out["cohorts"].([]any)
	if len(cohorts) != 2 {
		t.Fatalf("cohorts: %v", cohorts)
	}
	old := cohorts[0].(map[string]any)
	if old["new"] != float64(2) {
		t.Fatalf("old cohort: %v", old)
	}
	// of last week's 2 visitors, 1 returned this week
	ret := old["returning"].([]any)
	if len(ret) < 2 || ret[1] != float64(1) {
		t.Fatalf("returning: %v", ret)
	}
}

func TestAuthzAndRateLimit(t *testing.T) {
	f := setup(t)
	code, _ := do(t, f, "GET", Base+"/overview", "", nil)
	if code != 401 && code != 403 {
		t.Fatalf("guest overview: %d", code)
	}
	code, _ = do(t, f, "GET", Base+"/overview", f.userToken, nil)
	if code != 401 && code != 403 {
		t.Fatalf("user overview: %d", code)
	}
	var last int
	for i := 0; i < eventRate+2; i++ {
		last, _ = do(t, f, "POST", Base+"/event", "", map[string]any{"event": "pv", "distinctId": "visitor-zzzzzzzz"})
	}
	if last != 429 {
		t.Fatalf("rate limit: %d", last)
	}
}

func TestAuthedEventCarriesUser(t *testing.T) {
	f := setup(t)
	code, out := do(t, f, "POST", Base+"/event", f.userToken, map[string]any{"event": "app.open", "distinctId": "visitor-aaaaaaa1"})
	if code != 201 || out["tracked"] != true {
		t.Fatalf("track: %d %v", code, out)
	}
	var uid string
	if err := f.app.DB().Select("uid").From(table).Row(&uid); err != nil || uid != f.user.Id {
		t.Fatalf("uid: %q %v", uid, err)
	}
}
