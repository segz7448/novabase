package logstreams

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/tests"
)

func TestTLSRetriesPinnedDeliveryAndPrivacy(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	type delivery struct{ id, body string }
	var mu sync.Mutex
	var hits []delivery
	redirectHits := 0
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/ingest":
			if r.Header.Get("Content-Type") != "application/x-ndjson" || r.Method != http.MethodPost {
				t.Error("wrong delivery type or method")
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			hits = append(hits, delivery{r.Header.Get("Idempotency-Key"), string(body)})
			if len(hits) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
			} else {
				w.WriteHeader(http.StatusNoContent)
			}
		case "/redirect":
			http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
		case "/unexpected":
			redirectHits++
		}
	}))
	defer receiver.Close()
	p := &service{app: app, allow: map[string]bool{receiver.URL + "/ingest": true, receiver.URL + "/redirect": true}, client: httpClient()}
	p.client.Transport = receiver.Client().Transport
	if err := p.ensure(); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(Config{Enabled: true, Destination: "https", Endpoint: receiver.URL + "/ingest", Kind: "request", MinStatus: 400})
	if _, err := app.AuxDB().Insert("_nb_log_streams", dbx.Params{"name": "errors", "enabled": 1, "config": string(cfg), "epoch": "abcdefghijklmno"}).Execute(); err != nil {
		t.Fatal(err)
	}
	add := func(level int, attrs string) {
		t.Helper()
		if _, err := app.AuxDB().Insert("_logs", dbx.Params{"level": level, "message": "test password and alice@example.test", "data": attrs}).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	add(8, `{"type":"request","method":"POST","status":502,"url":"/contact/alice@example.test","health":{"authorization":"test-token"}}`)
	add(0, `{"type":"request","method":"GET","status":200}`)
	add(8, `{"type":"application","email":"alice@example.test"}`)
	ctx := context.Background()
	now := time.Now()
	run := func(worker *service) stream {
		t.Helper()
		s, err := worker.load("errors")
		if err != nil {
			t.Fatal(err)
		}
		if err = worker.deliver(ctx, s, now); err != nil {
			t.Fatal(err)
		}
		out, err := worker.load("errors")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := run(p)
	if first.State != "http_503" || first.Cursor != 0 || first.BatchEnd == 0 || first.Attempts != 1 || first.Next <= now.Unix() {
		t.Fatalf("incorrect first status: %+v", first)
	}
	add(8, `{"type":"request","method":"PATCH","status":503}`)
	// A fresh service retries the exact prior payload with the same idempotency key.
	next := &service{app: app, allow: p.allow, client: p.client}
	if err = next.ensure(); err != nil {
		t.Fatal(err)
	}
	second := run(next)
	if second.State != "delivered" || second.Cursor != first.BatchEnd || second.Attempts != 0 || second.BatchEnd != 0 {
		t.Fatalf("retry did not advance: %+v", second)
	}
	third := run(next)
	if third.Cursor <= second.Cursor {
		t.Fatal("later event did not advance")
	}
	if state := p.post(ctx, receiver.URL+"/redirect", "redirect", strings.NewReader("{}")); state != "http_307" {
		t.Fatalf("wrong redirect result: %s", state)
	}
	if state := p.post(ctx, receiver.URL+"/unexpected", "blocked", strings.NewReader("{}")); state != "endpoint_not_allowed" {
		t.Fatalf("wrong unlisted result: %s", state)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(hits) != 3 || hits[0] != hits[1] || hits[0].id == "" || hits[0].id == hits[2].id || redirectHits != 0 {
		t.Fatalf("bad dispatch: %#v", hits)
	}
	if strings.Contains(hits[0].body, "test-token") || strings.Contains(hits[0].body, "password") || strings.Contains(hits[0].body, "@") || strings.Contains(hits[0].body, "200") {
		t.Fatalf("unredacted or unfiltered delivery: %s", hits[0].body)
	}
	var item entry
	if json.Unmarshal([]byte(hits[0].body), &item) != nil || item.Method != "POST" || item.Status != 502 || item.Kind != "request" || !strings.HasSuffix(item.Captured, "Z") {
		t.Fatalf("bad redacted data: %s", hits[0].body)
	}
}
