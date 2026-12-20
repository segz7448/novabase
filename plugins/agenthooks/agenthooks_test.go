package agenthooks_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/agenthooks"
)

func setup(t *testing.T) (core.App, *core.Collection) {
	t.Helper()
	t.Setenv("NB_CRYPT_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	agenthooks.MustRegister(app, agenthooks.Config{Sync: true, Retries: 2, RetryDelay: 10 * time.Millisecond})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	col := core.NewBaseCollection("orders")
	col.Fields.Add(&core.TextField{Name: "item"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	return app, col
}

func addHook(t *testing.T, app core.App, kind, url string, events []string) {
	t.Helper()
	hc, _ := app.FindCollectionByNameOrId(agenthooks.HooksCollection)
	h := core.NewRecord(hc)
	h.Set("name", "h1")
	h.Set("kind", kind)
	h.Set("collection", "orders")
	h.Set("events", events)
	h.Set("url", url)
	h.Set("prompt", "Summarize the new order and notify sales")
	h.Set("secret", "s3cret")
	h.Set("enabled", true)
	if err := app.Save(h); err != nil {
		t.Fatal(err)
	}
}

func TestAgentHookDeliversSignedPayload(t *testing.T) {
	app, col := setup(t)
	var got agenthooks.Payload
	var sig, raw string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		raw, sig = string(b), r.Header.Get(agenthooks.SignatureHeader)
		_ = json.Unmarshal(b, &got)
	}))
	defer srv.Close()
	addHook(t, app, "agent", srv.URL, []string{"create"})

	rec := core.NewRecord(col)
	rec.Set("item", "keyboard")
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}

	if got.Event != "create" || got.Collection != "orders" || got.Record["item"] != "keyboard" {
		t.Fatalf("bad payload: %+v", got)
	}
	if got.Prompt == "" || got.Kind != "agent" {
		t.Fatalf("agent hook must carry the prompt: %+v", got)
	}
	if sig != agenthooks.Sign("s3cret", []byte(raw)) {
		t.Fatal("signature mismatch")
	}
	d, _ := app.FindRecordsByFilter(agenthooks.DeliveriesCollection, "success = true", "", 0, 0)
	if len(d) != 1 {
		t.Fatalf("expected 1 stored delivery, got %d", len(d))
	}
}

func TestOnlyConfiguredEventsFire(t *testing.T) {
	app, col := setup(t)
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { atomic.AddInt32(&n, 1) }))
	defer srv.Close()
	addHook(t, app, "webhook", srv.URL, []string{"delete"})
	rec := core.NewRecord(col)
	rec.Set("item", "x")
	_ = app.Save(rec)
	if atomic.LoadInt32(&n) != 0 {
		t.Fatal("create must not fire a delete-only hook")
	}
	_ = app.Delete(rec)
	if atomic.LoadInt32(&n) != 1 {
		t.Fatalf("delete should fire once, got %d", n)
	}
}

func TestRetriesThenRecordsFailure(t *testing.T) {
	app, col := setup(t)
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		w.WriteHeader(500)
	}))
	defer srv.Close()
	addHook(t, app, "webhook", srv.URL, []string{"create"})
	rec := core.NewRecord(col)
	rec.Set("item", "x")
	_ = app.Save(rec)
	if atomic.LoadInt32(&n) != 3 {
		t.Fatalf("expected 3 attempts, got %d", n)
	}
	d, _ := app.FindRecordsByFilter(agenthooks.DeliveriesCollection, "success = false", "", 0, 0)
	if len(d) != 1 || d[0].GetInt("attempts") != 3 || d[0].GetInt("status") != 500 {
		t.Fatalf("failure not recorded properly: %v", d)
	}
}

func TestWebhookCredentialsAreProtectedAtRest(t *testing.T) {
	app, _ := setup(t)
	addHook(t, app, "webhook", "http://127.0.0.1:1", []string{"create"})
	hooks, err := app.FindAllRecords(agenthooks.HooksCollection)
	if err != nil || len(hooks) != 1 {
		t.Fatal("unexpected fixture hooks", err)
	}
	hook := hooks[0]
	hook.Set("headers", map[string]string{"Authorization": "Bearer synthetic-header"})
	if err := app.Save(hook); err != nil {
		t.Fatal(err)
	}
	var secret, headers string
	if err := app.DB().Select("secret", "headers").From(agenthooks.HooksCollection).Row(&secret, &headers); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, "enc:v2:") || !strings.HasPrefix(headers, `"enc:v2:`) || strings.Contains(headers, "synthetic-header") {
		t.Fatal("webhook credentials not protected")
	}
	loaded, err := app.FindRecordById(agenthooks.HooksCollection, hook.Id)
	if err != nil || loaded.GetString("secret") != "s3cret" || !strings.Contains(loaded.GetString("headers"), "synthetic-header") {
		t.Fatal("webhook credentials did not roundtrip", err)
	}
}
