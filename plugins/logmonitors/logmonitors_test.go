package logmonitors

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/types"
)

func setup(t *testing.T) (*novabase.NovaBase, http.Handler) {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	MustRegister(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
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
	return app, h
}

func addLog(t *testing.T, app core.App, at time.Time, kind string, status int) {
	t.Helper()
	date, err := types.ParseDateTime(at)
	if err != nil {
		t.Fatal(err)
	}
	l := &core.Log{Created: date, Data: types.JSONMap[any]{"type": kind, "status": status}}
	l.Id = core.GenerateDefaultRandomId()
	if err := app.AuxSave(l); err != nil {
		t.Fatal(err)
	}
}

func addMonitor(t *testing.T, app core.App, name, metric string, threshold float64, min int) string {
	t.Helper()
	col, err := app.FindCollectionByNameOrId(Collection)
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(col)
	r.Set("name", name)
	r.Set("enabled", true)
	r.Set("metric", metric)
	r.Set("threshold", threshold)
	r.Set("window_minutes", 1)
	r.Set("min_requests", min)
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	return r.Id
}

func TestEvaluationStatesAndWindow(t *testing.T) {
	app, _ := setup(t)
	p := &plugin{app: app}
	now := time.Now().UTC().Truncate(time.Second)
	countID := addMonitor(t, app, "Server errors", countMetric, 2, 0)
	rateID := addMonitor(t, app, "Error ratio", rateMetric, 30, 6)
	for _, status := range []int{200, 404, 500, 502} {
		addLog(t, app, now.Add(-10*time.Second), "request", status)
	}
	addLog(t, app, now.Add(-8*time.Second), "other", 500)
	addLog(t, app, now.Add(-4*time.Second), "request", 500)  // inside the settling interval
	addLog(t, app, now.Add(-66*time.Second), "request", 500) // outside the window
	evaluate := func(at time.Time) (*core.Record, *core.Record) {
		t.Helper()
		rows, err := p.evaluate(at)
		if err != nil || len(rows) != 2 {
			t.Fatalf("evaluate: got %d records, error %v", len(rows), err)
		}
		m := map[string]*core.Record{rows[0].Id: rows[0], rows[1].Id: rows[1]}
		return m[countID], m[rateID]
	}
	count, rate := evaluate(now)
	if count.GetString("state") != "firing" || count.GetInt("last_value") != 2 || count.GetInt("last_requests") != 4 {
		t.Fatalf("unexpected count monitor: %+v", count.PublicExport())
	}
	if rate.GetString("state") != "no_data" || rate.GetFloat("last_value") != 50 {
		t.Fatalf("unexpected low-volume rate monitor: %+v", rate.PublicExport())
	}
	fired := count.GetString("last_fired")
	count, _ = evaluate(now.Add(time.Second))
	if fired == "" || count.GetString("last_fired") != fired {
		t.Fatal("repeated evaluation changed the firing timestamp")
	}
	count, _ = evaluate(now.Add(75 * time.Second))
	if count.GetString("state") != "no_data" || count.GetString("last_recovered") != "" {
		t.Fatal("lack of requests incorrectly counted as recovery")
	}
	for i := 0; i < 6; i++ {
		addLog(t, app, now.Add(80*time.Second), "request", 200)
	}
	count, rate = evaluate(now.Add(90 * time.Second))
	if count.GetString("state") != "healthy" || count.GetString("last_recovered") == "" || rate.GetString("state") != "healthy" {
		t.Fatal("healthy requests did not confirm recovery")
	}
	persisted, err := app.FindRecordById(Collection, countID)
	if err != nil || persisted.GetString("last_recovered") != count.GetString("last_recovered") {
		t.Fatalf("recovery not persisted: %v", err)
	}
}

func TestMonitorAPIIsPrivateAndProtectsState(t *testing.T) {
	app, h := setup(t)
	su, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	admin := core.NewRecord(su)
	admin.SetEmail("monitor-admin@example.test")
	admin.SetPassword("monitor-admin-test-password")
	if err := app.Save(admin); err != nil {
		t.Fatal(err)
	}
	token, err := admin.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body, token string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d (%s), want %d", method, path, w.Code, w.Body, status)
		}
		return w
	}
	evaluatePath := "/api/novabase/log-monitors/evaluate"
	configPath := "/api/collections/" + Collection + "/records"
	request("POST", evaluatePath, "", "", http.StatusUnauthorized)
	request("GET", configPath, "", "", http.StatusForbidden)
	request("POST", configPath, `{"name":"Bad","metric":"http_5xx_rate_pct","threshold":120,"window_minutes":5}`, token, http.StatusBadRequest)
	w := request("POST", configPath, `{"name":"Production","enabled":true,"metric":"http_5xx_count","threshold":1,"window_minutes":5,"state":"firing","last_value":5}`, token, http.StatusOK)
	var payload map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["state"] != "" || payload["last_value"] != float64(0) {
		t.Fatalf("stored user-supplied runtime state: %+v", payload)
	}
	w = request("POST", evaluatePath, "", token, http.StatusOK)
	if !strings.Contains(w.Body.String(), `"state":"no_data"`) {
		t.Fatalf("unexpected evaluation: %s", w.Body)
	}
	path := configPath + "/" + payload["id"].(string)
	w = request("PATCH", path, `{"threshold":3,"state":"healthy"}`, token, http.StatusOK)
	if !strings.Contains(w.Body.String(), `"state":"no_data"`) || !strings.Contains(w.Body.String(), `"threshold":3`) {
		t.Fatalf("unexpected edit: %s", w.Body)
	}
	settings, err := app.Settings().Clone()
	if err != nil {
		t.Fatal(err)
	}
	settings.Logs.MaxDays = 0
	if err := app.Save(settings); err != nil {
		t.Fatal(err)
	}
	request("POST", evaluatePath, "", token, http.StatusBadRequest)
}

func TestScheduleAndStaleConfig(t *testing.T) {
	app, _ := setup(t)
	id := addMonitor(t, app, "Server errors", countMetric, 1, 0)
	stale, err := app.FindRecordById(Collection, id)
	if err != nil {
		t.Fatal(err)
	}
	addLog(t, app, time.Now().Add(-10*time.Second), "request", 503)
	found := false
	for _, job := range app.Cron().Jobs() {
		if job.Id() == "__nbLogMonitors__" {
			found = true
			if job.Expression() != "* * * * *" {
				t.Fatalf("unexpected schedule: %s", job.Expression())
			}
			job.Run()
		}
	}
	if !found {
		t.Fatal("missing cron registration")
	}
	stale.Set("threshold", 2)
	if err := app.Save(stale); err != nil {
		t.Fatal(err)
	}
	updated, err := app.FindRecordById(Collection, id)
	if err != nil || updated.GetString("state") != "firing" || updated.GetInt("threshold") != 2 {
		t.Fatalf("stale config overwrote the evaluated state: %v, %v", updated, err)
	}
}
