package ipfirewall

import (
	"net/http/httptest"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

func TestPolicy(t *testing.T) {
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	if err := Register(app, Config{Allow: "192.0.2.0/24, 2001:db8::/32", Deny: "192.0.2.9", TrustedProxies: "10.0.0.0/24"}); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: router}); err != nil {
		t.Fatal(err)
	}
	handler, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, peer, forwarded string
		want                  int
	}{
		{"allowed direct IPv4", "192.0.2.8:5000", "", 200},
		{"deny wins", "192.0.2.9:5000", "", 403},
		{"not on allowlist", "203.0.113.8:5000", "", 403},
		{"allowed direct IPv6", "[2001:db8::8]:5000", "", 200},
		{"direct peer ignores forwarding header", "192.0.2.8:5000", "203.0.113.8", 200},
		{"trusted chain identifies client", "10.0.0.5:5000", "192.0.2.8, 10.0.0.2", 200},
		{"missing trusted proxy client", "10.0.0.5:5000", "", 403},
		{"malformed trusted proxy header", "10.0.0.5:5000", "invalid", 403},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/api/health", nil)
			req.RemoteAddr = c.peer
			if c.forwarded != "" {
				req.Header.Set("X-Forwarded-For", c.forwarded)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("status %d want %d: %s", rec.Code, c.want, rec.Body.String())
			}
			if rec.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("protected API response must not be cached")
			}
		})
	}
}

func TestInvalidConfigStopsRegistration(t *testing.T) {
	if err := Register(nil, Config{Allow: "192.0.2.0/40"}); err == nil {
		t.Fatal("expected invalid CIDR to be rejected")
	}
	if err := Register(nil, Config{Deny: "192.0.2.1,"}); err == nil {
		t.Fatal("expected empty entry to be rejected")
	}
}
