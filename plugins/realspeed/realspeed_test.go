package realspeed

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

func TestRealSpeedHTTPAndPrivacy(t *testing.T) {
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	c, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	su := core.NewRecord(c)
	su.Set("email", "admin@example.test")
	su.SetPassword("random-test-password-448")
	if err := app.Save(su); err != nil {
		t.Fatal(err)
	}
	token, err := su.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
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
	request := func(method, path, body string, headers map[string]string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://test.local"+Base+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		return w
	}
	auth := map[string]string{"Authorization": token}
	request("GET", "/summary", "", nil, 401)
	request("GET", "/streams", "", nil, 401)
	request("PUT", "/streams", `{"name":"checkout","enabled":false}`, nil, 401)
	request("PUT", "/streams", `{"name":"checkout","enabled":false}`, auth, 200)
	request("POST", "/collect", `{"stream":"checkout","lcp":3333}`, nil, 204)
	request("POST", "/collect", `{"stream":"unknown","ttfb":600}`, nil, 204)
	request("PUT", "/streams", `{"name":"checkout","enabled":true}`, auth, 200)
	request("PUT", "/streams", `{"name":"blog","enabled":true}`, auth, 200)
	for _, body := range []string{
		`{"stream":"checkout","lcp":2700,"cls":95,"inp":50,"ttfb":450}`,
		`{"stream":"checkout","lcp":3500,"cls":101,"inp":200,"ttfb":800}`,
		`{"stream":"checkout","lcp":800,"cls":0,"inp":350,"ttfb":200}`,
		`{"stream":"checkout","lcp":2500}`,
		`{"stream":"blog","lcp":6000}`,
	} {
		request("POST", "/collect", body, map[string]string{"Origin": "https://test.local", "Sec-Fetch-Site": "same-origin"}, 204)
	}
	bad := `{"stream":"checkout","lcp":7000}`
	request("POST", "/collect", bad, map[string]string{"Origin": "https://other.test"}, 403)
	request("POST", "/collect", bad, map[string]string{"Sec-Fetch-Site": "same-site"}, 403)
	request("POST", "/collect", bad, map[string]string{"Sec-GPC": "1"}, 204)
	request("POST", "/collect", bad, map[string]string{"DNT": "1"}, 204)
	request("POST", "/collect", bad+strings.Repeat(" ", 600), nil, 413)
	request("POST", "/collect?anything=1", bad, nil, 400)
	for _, body := range []string{`{"stream":"checkout","visitor":"secret","lcp":300}`, `{"stream":"checkout","lcp":-1}`, `{"stream":"checkout","lcp":1.2}`, `{"stream":"checkout","cls":20001}`, `{"stream":"checkout"}`, bad + ` {}`} {
		request("POST", "/collect", body, nil, 400)
	}
	response := request("GET", "/summary?stream=checkout&days=7", "", auth, 200)
	var out struct {
		Metrics []summary `json:"metrics"`
		Trend   []struct {
			Day     string    `json:"day"`
			Metrics []summary `json:"metrics"`
		} `json:"trend"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Trend) != 7 || len(out.Metrics) != 4 {
		t.Fatalf("summary shape: %s", response.Body)
	}
	lcp := out.Metrics[1]
	if lcp.Samples != 4 || lcp.P75 == nil || *lcp.P75 != 3000 || lcp.GoodPct == nil || *lcp.GoodPct != 50 {
		t.Fatalf("unexpected LCP summary: %s", response.Body)
	}
	var rows int
	if err := app.DB().NewQuery(`SELECT count(*) FROM _nb_realspeed_histograms`).Row(&rows); err != nil || rows != 14 {
		t.Fatalf("histogram rows: %d %v", rows, err)
	}
	old := dayOf(time.Now()) - 30
	if _, err := app.DB().NewQuery(`INSERT INTO _nb_realspeed_histograms VALUES ('checkout',{:day},'lcp',800,100)`).Bind(dbx.Params{"day": old}).Execute(); err != nil {
		t.Fatal(err)
	}
	if err := prune(app, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := app.DB().NewQuery(`SELECT count(*) FROM _nb_realspeed_histograms WHERE day<={:day}`).Bind(dbx.Params{"day": old}).Row(&rows); err != nil || rows != 0 {
		t.Fatalf("retention: %d %v", rows, err)
	}
	request("DELETE", "/streams/checkout", "", auth, http.StatusNoContent)
	request("POST", "/collect", bad, nil, http.StatusNoContent)
	if err := app.DB().NewQuery(`SELECT count(*) FROM _nb_realspeed_histograms WHERE stream='checkout'`).Row(&rows); err != nil || rows != 0 {
		t.Fatalf("stream removal: %d %v", rows, err)
	}
	if err := app.AuxDB().NewQuery(`SELECT count(*) FROM _logs WHERE data LIKE '%/real-speed/collect%'`).Row(&rows); err != nil || rows != 0 {
		t.Fatalf("collector logs: %d %v", rows, err)
	}
}

func TestBudget(t *testing.T) {
	now := time.Now()
	b := &budget{tokens: 120}
	for i := 0; i < 120; i++ {
		if !b.take(now) {
			t.Fatalf("unexpected block at %d", i)
		}
	}
	if b.take(now) || !b.take(now.Add(time.Second)) {
		t.Fatal("budget did not block then refill")
	}
}
