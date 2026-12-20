package apis_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
	"github.com/segz7448/novabase/tools/logger"
)

func assertPrivateDownload(t testing.TB, _ *tests.TestApp, res *http.Response) {
	t.Helper()
	if got := res.Header.Values("Cache-Control"); len(got) != 1 || got[0] != "private, no-store" {
		t.Errorf("expected private, no-store; got %q", got)
	}
	if got := res.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("expected no-referrer; got %q", got)
	}
}

func TestDownloadActivityLogExcludesTokens(t *testing.T) {
	t.Parallel()
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()

	if err := app.CreateBackup(t.Context(), "request-logging-fixture.zip"); err != nil {
		t.Fatal(err)
	}
	admins, err := app.FindAllRecords(core.CollectionNameSuperusers)
	if err != nil || len(admins) == 0 {
		t.Fatalf("fixture superuser not available: %v", err)
	}
	token, err := admins[0].NewFileToken()
	if err != nil {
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
	app.Settings().Logs.MaxDays = 1
	batch := app.Logger().Handler().(*logger.BatchHandler)
	batch.SetLevel(slog.LevelInfo)
	flush := context.WithValue(t.Context(), logger.BlockKey, true)

	const route = "/api/backups/request-logging-fixture.zip"
	const refPath = "https://example.invalid/api/files/test/file.png"
	const synthetic = "synthetic-redaction-marker"
	for _, tt := range []struct {
		query  string
		status int
	}{
		{"?%74oken=" + url.QueryEscape(token) + "&TOKEN=" + synthetic + "&download=1", http.StatusOK},
		{"?token=" + synthetic, http.StatusForbidden},
		{"?broken=%ZZ&token=" + synthetic, http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodGet, route+tt.query, nil)
		req.Header.Set("Referer", refPath+"?token="+url.QueryEscape(token)+"#"+synthetic)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != tt.status {
			t.Fatalf("request status = %d, want %d", res.Code, tt.status)
		}
		assertPrivateDownload(t, app, res.Result())
	}

	var entries []*core.Log
	deadline := time.Now().Add(3 * time.Second)
	for {
		if err := batch.WriteAll(flush); err != nil {
			t.Fatal(err)
		}
		entries = nil
		if err := app.LogQuery().AndWhere(dbx.NewExp("json_extract(data, '$.type') = {:type}", dbx.Params{"type": "request"})).All(&entries); err != nil {
			t.Fatal(err)
		}
		if len(entries) == 3 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(entries) != 3 {
		t.Fatalf("got %d request logs, want 3", len(entries))
	}
	want := map[string]int{route: 2, route + "?download=1": 1}
	for _, entry := range entries {
		data, err := entry.Data.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{token, synthetic} {
			if strings.Contains(entry.Message, secret) || strings.Contains(string(data), secret) {
				t.Error("download credential reached the stored request log")
			}
		}
		logged, _ := entry.Data["url"].(string)
		if entry.Message != "GET "+logged || entry.Data["referer"] != refPath {
			t.Error("expected an activity log with path, method and sanitized referrer")
		}
		want[logged]--
	}
	for _, n := range want {
		if n != 0 {
			t.Error("request logs did not preserve the expected safe URL fields")
			break
		}
	}
}
