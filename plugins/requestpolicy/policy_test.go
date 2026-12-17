package requestpolicy

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

func writeTestFile(t *testing.T, path string, body []byte) string {
	t.Helper()
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func keyPair(t *testing.T) (Issuer, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return Issuer{"issuer-nova", []SigningKey{{"current", "EdDSA", string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))}}}, priv
}

func signed(t *testing.T, meth jwt.SigningMethod, key any, kid string, claims jwt.RegisteredClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(meth, claims)
	token.Header["kid"] = kid
	raw, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return "Bearer " + raw
}

func TestServiceVerification(t *testing.T) {
	issuer, private := keyPair(t)
	trust, err := compileTrust([]Issuer{issuer}, []TokenGate{{ID: "gate", Paths: []string{"/private/*"}, Methods: []string{"GET"}, Issuers: []string{issuer.Issuer}, Audience: "backend"}})
	if err != nil {
		t.Fatal(err)
	}
	gates := trust.gatesFor("HEAD", []string{"/private/files"})
	if len(gates) != 1 || len(trust.gatesFor("PUT", []string{"/private/files"})) != 0 {
		t.Fatal("method selection")
	}
	now := time.Now()
	for _, c := range []struct {
		name, iss, aud, kid string
		exp, nbf            *jwt.NumericDate
		method              jwt.SigningMethod
		key                 any
		valid               bool
	}{
		{"valid", issuer.Issuer, "backend", "current", jwt.NewNumericDate(now.Add(time.Minute)), nil, jwt.SigningMethodEdDSA, private, true},
		{"wrong audience", issuer.Issuer, "unrelated", "current", jwt.NewNumericDate(now.Add(time.Minute)), nil, jwt.SigningMethodEdDSA, private, false},
		{"wrong issuer", "other", "backend", "current", jwt.NewNumericDate(now.Add(time.Minute)), nil, jwt.SigningMethodEdDSA, private, false},
		{"wrong kid", issuer.Issuer, "backend", "other", jwt.NewNumericDate(now.Add(time.Minute)), nil, jwt.SigningMethodEdDSA, private, false},
		{"missing expiry", issuer.Issuer, "backend", "current", nil, nil, jwt.SigningMethodEdDSA, private, false},
		{"expired", issuer.Issuer, "backend", "current", jwt.NewNumericDate(now.Add(-time.Minute)), nil, jwt.SigningMethodEdDSA, private, false},
		{"future nbf", issuer.Issuer, "backend", "current", jwt.NewNumericDate(now.Add(time.Minute)), jwt.NewNumericDate(now.Add(time.Minute)), jwt.SigningMethodEdDSA, private, false},
		{"algorithm mismatch", issuer.Issuer, "backend", "current", jwt.NewNumericDate(now.Add(time.Minute)), nil, jwt.SigningMethodHS256, []byte("synthetic-key"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw := signed(t, c.method, c.key, c.kid, jwt.RegisteredClaims{Issuer: c.iss, Audience: jwt.ClaimStrings{c.aud}, ExpiresAt: c.exp, NotBefore: c.nbf, Subject: "robot"})
			h := http.Header{"Authorization": []string{raw}}
			id, ok := trust.verify(h, gates)
			if ok != c.valid {
				t.Fatalf("verification ok = %v", ok)
			}
			if ok && (id.Issuer != c.iss || id.Subject != "robot") {
				t.Fatalf("identity: %+v", id)
			}
			h.Add("Authorization", raw)
			if _, ok := trust.verify(h, gates); ok {
				t.Fatal("duplicate Authorization accepted")
			}
		})
	}
}

func TestRequestPolicyFlows(t *testing.T) {
	dir := t.TempDir()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: dir, HideStartBanner: true})
	issuer, key := keyPair(t)
	cfg := Policy{
		Firewall: []FirewallRule{
			{"watch", "log", Selector{Hosts: []string{"*.example.test"}, Paths: []string{"/sites/demo/*"}}},
			{"allow-demo", "allow", Selector{Hosts: []string{"app.example.test"}, Paths: []string{"/sites/demo/*"}, Methods: []string{"GET"}, Headers: []HeaderCondition{{"X-Preview", "equals", "demo"}}}},
			{"deny-demo", "block", Selector{Paths: []string{"/sites/demo/*"}}},
			{"deny-batch-record-create", "block", Selector{Paths: []string{"/api/collections/users/records"}, Methods: []string{"POST"}}},
		},
		Issuers:       []Issuer{issuer},
		ServiceRoutes: []TokenGate{{"sync", []string{"/api/sync/*"}, nil, []string{issuer.Issuer}, "backend"}},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	calls, adapterCalls := 0, 0
	if err := Register(app, Config{
		PolicyFile:  writeTestFile(t, filepath.Join(dir, "policy.json"), raw),
		OpenAPIFile: writeTestFile(t, filepath.Join(dir, "openapi.json"), []byte(`{"openapi":"3.1.0","paths":{"/api/documented/{differentName}":{"get":{}}}}`)),
		Evaluators: []NamedEvaluator{{"frontend", func(_ context.Context, s Sample) (any, error) {
			adapterCalls++
			return map[string]bool{"sawSample": s.Path == "/sites/demo/plan"}, nil
		}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	app.Settings().Batch.Enabled = true
	app.Settings().Batch.MaxRequests = 10
	col, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	admin := core.NewRecord(col)
	admin.SetEmail("policy-owner@example.test")
	admin.SetPassword("syntheticPassword123")
	if err := app.Save(admin); err != nil {
		t.Fatal(err)
	}
	adminToken, err := admin.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	svc := signed(t, jwt.SigningMethodEdDSA, key, "current", jwt.RegisteredClaims{Issuer: issuer.Issuer, Audience: jwt.ClaimStrings{"backend"}, Subject: "service-account", ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute))})
	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	r.GET("/api/sync/{id}", func(e *core.RequestEvent) error {
		id, ok := ServiceIdentity(e.Request.Context())
		if !ok || id.Subject != "service-account" || e.Auth != nil {
			return e.InternalServerError("lost identity or changed NovaBase auth", nil)
		}
		return e.NoContent(204)
	})
	r.GET("/api/documented/{name}", func(e *core.RequestEvent) error { return e.NoContent(204) })
	r.GET("/api/fails/{name}", func(e *core.RequestEvent) error { return e.BadRequestError("synthetic failure", nil) })
	server := new(http.Server)
	// Model an outer hosted-site dispatcher installed by another OnServe plugin.
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		next := e.Server.Handler
		e.Server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/sites/") {
				calls++
				w.Header().Set("Cache-Control", "public, max-age=60")
				w.WriteHeader(204)
				return
			}
			next.ServeHTTP(w, r)
		})
		return nil
	})
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: r, Server: server}, func(e *core.ServeEvent) error {
		h, err := e.Router.BuildMux()
		e.Server.Handler = h
		return err
	}); err != nil {
		t.Fatal(err)
	}
	send := func(method, target, auth, body string, extra http.Header) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if extra != nil {
			req.Header = extra.Clone()
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := send("GET", "https://app.example.test/sites/demo/plan", "", "", nil); rec.Code != 403 || calls != 0 {
		t.Fatalf("firewall: %d calls=%d", rec.Code, calls)
	}
	if rec := send("HEAD", "https://APP.example.test:443/sites/demo/plan", "", "", http.Header{"X-Preview": []string{"demo"}}); rec.Code != 204 || calls != 1 || rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("allowed: %d calls=%d, %v", rec.Code, calls, rec.Header())
	}
	if rec := send("GET", "/api/sync/a%2fb", svc, "", nil); rec.Code != 400 {
		t.Fatalf("noncanonical: %d", rec.Code)
	}
	if rec := send("GET", "/api/sync/private-id", "", "", nil); rec.Code != 401 || rec.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("missing token: %d", rec.Code)
	}
	for _, op := range []struct {
		path string
		code int
	}{{"/api/sync/private-id?secret=query", 204}, {"/api/sync/another-id", 204}, {"/api/documented/private-id", 204}, {"/api/fails/private-id", 400}, {"/api/no-route/private-id", 404}} {
		if rec := send("GET", op.path, svc, "", http.Header{"X-Private": []string{"synthetic-secret"}}); rec.Code != op.code {
			t.Fatalf("%s returned %d: %s", op.path, rec.Code, rec.Body)
		}
	}
	if rec := send("GET", Base+"/discovery", "", "", nil); rec.Code != 401 {
		t.Fatalf("anonymous discovery: %d", rec.Code)
	}
	discovery := send("GET", Base+"/discovery", adminToken, "", nil)
	var report discoveryReport
	if json.Unmarshal(discovery.Body.Bytes(), &report) != nil || discovery.Code != 200 || len(report.Missing) != 1 || report.Missing[0].Path != "/api/sync/{id}" || report.Missing[0].Count != 2 {
		t.Fatalf("discovery: %d %s", discovery.Code, discovery.Body)
	}
	for _, bad := range []string{"private-id", "another-id", "query", "synthetic-secret", svc} {
		if strings.Contains(discovery.Body.String(), bad) {
			t.Fatal("discovery retained request metadata")
		}
	}
	readStatus := func() map[string]any {
		t.Helper()
		status := send("GET", Base+"/status", adminToken, "", nil)
		var out map[string]any
		if err := json.Unmarshal(status.Body.Bytes(), &out); err != nil || status.Code != 200 {
			t.Fatalf("policy status: %d %s", status.Code, status.Body)
		}
		return out
	}
	before := readStatus()
	deny := send("POST", Base+"/simulate", adminToken, `{"host":"app.example.test","method":"GET","path":"/sites/demo/plan"}`, nil)
	if deny.Code != 200 || adapterCalls != 0 || !strings.Contains(deny.Body.String(), `"status":"not-reached"`) {
		t.Fatalf("blocked preview: %s", deny.Body)
	}
	allow := send("POST", Base+"/simulate", adminToken, `{"host":"app.example.test","method":"GET","path":"/sites/demo/plan","headers":{"x-preview":["demo"]}}`, nil)
	if allow.Code != 200 || adapterCalls != 1 || calls != 1 || !strings.Contains(allow.Body.String(), `"sawSample":true`) {
		t.Fatalf("allowed preview: %s", allow.Body)
	}
	draft := send("POST", Base+"/simulate", adminToken, `{"host":"app.example.test","method":"GET","path":"/sites/demo/plan","firewallDraft":[]}`, nil)
	if draft.Code != 200 || !strings.Contains(draft.Body.String(), `"policy":"draft"`) {
		t.Fatalf("draft preview: %s", draft.Body)
	}
	after := readStatus()
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("simulator wrote counters or live policy: before=%+v after=%+v", before, after)
	}
	users, err := app.FindCachedCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	batch := send("POST", "/api/batch", adminToken, `{"requests":[{"method":"POST","url":"/api/collections/`+users.Id+`/records","body":{"email":"new-user@example.test"}}]}`, nil)
	if batch.Code != 400 || !strings.Contains(batch.Body.String(), "blocked by application firewall") {
		t.Fatalf("batch guard: %d %s", batch.Code, batch.Body)
	}
}

func TestInvalidConfig(t *testing.T) {
	if _, err := compileRules([]FirewallRule{{"bad", "bypass", Selector{}}}); err == nil {
		t.Fatal("unknown action accepted")
	}
	if _, err := newDiscovery([]byte(`{"openapi":"3.1.0","paths":{"/api/test":{"$ref":"elsewhere"}}}`)); err == nil {
		t.Fatal("unexpanded path accepted")
	}
	if err := Register(nil, Config{PolicyFile: writeTestFile(t, filepath.Join(t.TempDir(), "invalid"), []byte(`{"firewal":[]}`))}); err == nil {
		t.Fatal("unknown policy keys were accepted")
	}
}
