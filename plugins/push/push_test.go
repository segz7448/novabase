package push

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/inbox"
)

// testSub is a browser-side subscription: the private key stays here, the
// server only ever sees the public parts.
type testSub struct {
	priv    *ecdh.PrivateKey
	pubB64  string
	auth    []byte
	authB64 string
}

func newTestSub(t *testing.T) testSub {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}
	return testSub{
		priv:    priv,
		pubB64:  base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		auth:    auth,
		authB64: base64.RawURLEncoding.EncodeToString(auth),
	}
}

// decrypt is the receiver half of RFC 8291, written independently of the
// sender so the round trip proves the wire format.
func decrypt(t *testing.T, sub testSub, body []byte) []byte {
	t.Helper()
	if len(body) < 21 {
		t.Fatal("short body")
	}
	salt := body[:16]
	idlen := int(body[20])
	asPub := body[21 : 21+idlen]
	ciphertext := body[21+idlen:]
	peer, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := sub.priv.ECDH(peer)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, sub.auth)
	mac.Write(shared)
	prkKey := mac.Sum(nil)
	keyInfo := append([]byte("WebPush: info\x00"), sub.priv.PublicKey().Bytes()...)
	keyInfo = append(keyInfo, asPub...)
	ikm := hkdfExpand(prkKey, keyInfo, 32)
	mac = hmac.New(sha256.New, salt)
	mac.Write(ikm)
	prk := mac.Sum(nil)
	cek := hkdfExpand(prk, []byte("Content-Encoding: aes128gcm\x00"), 16)
	nonce := hkdfExpand(prk, []byte("Content-Encoding: nonce\x00"), 12)
	block, _ := aes.NewCipher(cek)
	g, _ := cipher.NewGCM(block)
	plain, err := g.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		t.Fatal("missing last-record delimiter")
	}
	return plain[:len(plain)-1]
}

// pushServer is a mock push service verifying the exact RFC 8292 + RFC 8291
// wire protocol for every request it receives.
type pushServer struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	payloads []map[string]any
	headers  []http.Header
	status   int // 0 means 201
	calls    int
}

func newPushServer(t *testing.T, sub testSub) *pushServer {
	p := &pushServer{t: t}
	p.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.calls++
		p.mu.Unlock()
		authz := r.Header.Get("Authorization")
		if !strings.HasPrefix(authz, "vapid t=") {
			http.Error(w, "bad auth scheme", 401)
			return
		}
		parts := strings.Split(strings.TrimPrefix(authz, "vapid t="), ",k=")
		if len(parts) != 2 {
			http.Error(w, "bad vapid header", 401)
			return
		}
		pubRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil || len(pubRaw) != 65 {
			http.Error(w, "bad vapid key", 401)
			return
		}
		x, y := elliptic.Unmarshal(elliptic.P256(), pubRaw)
		if x == nil {
			http.Error(w, "bad vapid point", 401)
			return
		}
		if _, err := jwt.Parse(parts[0], func(tk *jwt.Token) (any, error) {
			if tk.Method.Alg() != "ES256" {
				return nil, fmt.Errorf("alg %s", tk.Method.Alg())
			}
			return &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, nil
		}, jwt.WithAudience("https://"+r.Host), jwt.WithValidMethods([]string{"ES256"})); err != nil {
			http.Error(w, "jwt: "+err.Error(), 401)
			return
		}
		if r.Header.Get("Content-Encoding") != "aes128gcm" {
			http.Error(w, "bad encoding", 400)
			return
		}
		if r.Header.Get("TTL") == "" {
			http.Error(w, "missing TTL", 400)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read", 500)
			return
		}
		plain := decrypt(t, sub, raw)
		var payload map[string]any
		if err := json.Unmarshal(plain, &payload); err != nil {
			http.Error(w, "payload not json", 400)
			return
		}
		p.mu.Lock()
		p.payloads = append(p.payloads, payload)
		p.headers = append(p.headers, r.Header.Clone())
		p.mu.Unlock()
		if p.status != 0 {
			w.WriteHeader(p.status)
			return
		}
		w.WriteHeader(201)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *pushServer) received() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]map[string]any, len(p.payloads))
	copy(out, p.payloads)
	return out
}

func (p *pushServer) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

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
	inbox.Register(app)
	Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	u := core.NewRecord(users)
	u.Set("email", "push@b.test")
	u.Set("name", "Push User")
	u.SetPassword("password123456")
	if err := app.Save(u); err != nil {
		t.Fatal(err)
	}
	ut, err := u.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	supers, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	su := core.NewRecord(supers)
	su.Set("email", "push-admin@b.test")
	su.SetPassword("password123456")
	if err := app.Save(su); err != nil {
		t.Fatal(err)
	}
	at, err := su.NewAuthToken()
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
	return &fixture{app: app, h: h, user: u, userToken: ut, adminToken: at}
}

func do(t *testing.T, f *fixture, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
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

func subscribe(t *testing.T, f *fixture, srv *pushServer, sub testSub) string {
	t.Helper()
	f.app.Store().Set("novabase.push.http", srv.srv.Client())
	code, out := do(t, f, "POST", Base+"/subscriptions", f.userToken, map[string]any{
		"endpoint": srv.srv.URL + "/push/abc",
		"keys":     map[string]string{"p256dh": sub.pubB64, "auth": sub.authB64},
	})
	if code != 200 {
		t.Fatalf("subscribe: %d %v", code, out)
	}
	id, _ := out["id"].(string)
	if id == "" {
		t.Fatalf("no id: %v", out)
	}
	return id
}

func TestSubscribeSendDelivered(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	subscribe(t, f, srv, sub)

	code, out := do(t, f, "POST", Base+"/send", f.adminToken, map[string]any{
		"collection": "users",
		"recipient":  f.user.Id,
		"title":      "Order ready",
		"body":       "Pick it up",
		"url":        "/orders/9",
		"ttl":        60,
		"urgency":    "high",
		"topic":      "order-9",
		"data":       map[string]any{"order": 9},
	})
	if code != 201 {
		t.Fatalf("send: %d %v", code, out)
	}
	if out["pending"] != float64(1) || out["subscriptions"] != float64(1) {
		t.Fatalf("summary: %v", out)
	}
	drainOne(t, f.app)
	got := srv.received()
	if len(got) != 1 {
		t.Fatalf("server got %d pushes", len(got))
	}
	p := got[0]
	if p["title"] != "Order ready" || p["body"] != "Pick it up" || p["url"] != "/orders/9" {
		t.Fatalf("payload: %v", p)
	}
	if srv.headers[0].Get("Urgency") != "high" || srv.headers[0].Get("Topic") != "order-9" || srv.headers[0].Get("TTL") != "60" {
		t.Fatalf("headers: %v", srv.headers[0])
	}
	// the delivery row is tracked
	code, out = do(t, f, "GET", Base+"/deliveries", f.adminToken, nil)
	if code != 200 {
		t.Fatalf("deliveries: %d", code)
	}
	items, _ := out["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("deliveries: %v", out)
	}
	row, _ := items[0].(map[string]any)
	if row["status"] != StatusAccepted || row["httpStatus"] != float64(201) || row["attempts"] != float64(1) {
		t.Fatalf("row: %v", row)
	}
}

func TestSendGoneRemovesSubscription(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	srv.status = 410
	subscribe(t, f, srv, sub)
	code, out := do(t, f, "POST", Base+"/send", f.adminToken, map[string]any{
		"collection": "users", "recipient": f.user.Id, "title": "hi",
	})
	if code != 201 {
		t.Fatalf("send: %d %v", code, out)
	}
	drainOne(t, f.app)
	_, out = do(t, f, "GET", Base+"/jobs/"+out["id"].(string), f.adminToken, nil)
	if out["gone"] != float64(1) {
		t.Fatalf("summary: %v", out)
	}
	code, out = do(t, f, "GET", Base+"/subscriptions", f.userToken, nil)
	if code != 200 {
		t.Fatalf("list: %d", code)
	}
	if items, _ := out["items"].([]any); len(items) != 0 {
		t.Fatalf("subscription was not removed: %v", out)
	}
}

func TestSendRetriesServerError(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	subscribe(t, f, srv, sub)
	srv.status = 503
	code, out := do(t, f, "POST", Base+"/send", f.adminToken, map[string]any{"collection": "users", "recipient": f.user.Id, "title": "hi"})
	if code != 201 {
		t.Fatalf("send: %d %v", code, out)
	}
	job := out["id"].(string)
	drainOne(t, f.app)
	_, out = do(t, f, "GET", Base+"/jobs/"+job, f.adminToken, nil)
	if out["deliveries"].([]any)[0].(map[string]any)["status"] != StatusRetry {
		t.Fatalf("first attempt: %v", out)
	}
	srv.mu.Lock()
	srv.status = 0
	srv.mu.Unlock()
	if _, err := f.app.DB().NewQuery(`UPDATE ` + delTable + ` SET due=0 WHERE job={:job}`).Bind(dbx.Params{"job": job}).Execute(); err != nil {
		t.Fatal(err)
	}
	drainOne(t, f.app)
	_, out = do(t, f, "GET", Base+"/jobs/"+job, f.adminToken, nil)
	if out["accepted"] != float64(1) {
		t.Fatalf("summary: %v", out)
	}
	row := out["deliveries"].([]any)[0].(map[string]any)
	if row["attempts"] != float64(2) || row["status"] != StatusAccepted {
		t.Fatalf("row: %v", row)
	}
}

func TestSendIdempotency(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	subscribe(t, f, srv, sub)
	send := func() (int, map[string]any) {
		var reader = strings.NewReader(`{"collection":"users","recipient":"` + f.user.Id + `","title":"same"}`)
		req := httptest.NewRequest("POST", Base+"/send", reader)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", f.adminToken)
		req.Header.Set("Idempotency-Key", "send-1")
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	code, out := send()
	if code != 201 || out["replayed"] != false {
		t.Fatalf("first: %d %v", code, out)
	}
	drainOne(t, f.app)
	code, out = send()
	if code != 200 || out["replayed"] != true || out["accepted"] != float64(1) {
		t.Fatalf("replay: %d %v", code, out)
	}
	if srv.callCount() != 1 {
		t.Fatalf("replay resent the push: %d calls", srv.callCount())
	}
	// same key, different content: 409
	req := httptest.NewRequest("POST", Base+"/send", strings.NewReader(`{"collection":"users","recipient":"`+f.user.Id+`","title":"changed"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", f.adminToken)
	req.Header.Set("Idempotency-Key", "send-1")
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != 409 {
		t.Fatalf("conflict: %d", rec.Code)
	}
	if srv.callCount() != 1 {
		t.Fatalf("conflict resent the push: %d calls", srv.callCount())
	}
}

func TestSubscribeValidation(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	cases := []map[string]any{
		{"endpoint": "http://evil.example.com/x", "keys": map[string]string{"p256dh": sub.pubB64, "auth": sub.authB64}},
		{"endpoint": "ftp://example.com/x", "keys": map[string]string{"p256dh": sub.pubB64, "auth": sub.authB64}},
		{"endpoint": "https://push.example.com/x", "keys": map[string]string{"p256dh": "AAAA", "auth": sub.authB64}},
		{"endpoint": "https://push.example.com/x", "keys": map[string]string{"p256dh": sub.pubB64, "auth": "c2hvcnQ"}},
	}
	for i, c := range cases {
		code, _ := do(t, f, "POST", Base+"/subscriptions", f.userToken, c)
		if code != 400 {
			t.Fatalf("case %d: got %d", i, code)
		}
	}
}

func TestSubscriptionAuthorization(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	id := subscribe(t, f, srv, sub)

	// a second user cannot see or remove the first user's subscription
	users, _ := f.app.FindCollectionByNameOrId("users")
	other := core.NewRecord(users)
	other.Set("email", "other@b.test")
	other.SetPassword("password123456")
	if err := f.app.Save(other); err != nil {
		t.Fatal(err)
	}
	ot, _ := other.NewAuthToken()
	code, out := do(t, f, "GET", Base+"/subscriptions", ot, nil)
	if code != 200 || len(out["items"].([]any)) != 0 {
		t.Fatalf("other user sees subscriptions: %d %v", code, out)
	}
	code, _ = do(t, f, "DELETE", Base+"/subscriptions/"+id, ot, nil)
	if code != 404 {
		t.Fatalf("other user delete: %d", code)
	}
	// superusers cannot subscribe as users, guests get rejected
	code, _ = do(t, f, "POST", Base+"/subscriptions", f.adminToken, map[string]any{
		"endpoint": srv.srv.URL + "/push/x", "keys": map[string]string{"p256dh": sub.pubB64, "auth": sub.authB64},
	})
	if code != 403 {
		t.Fatalf("superuser subscribe: %d", code)
	}
	code, _ = do(t, f, "GET", Base+"/subscriptions", "", nil)
	if code != 401 && code != 403 {
		t.Fatalf("guest: %d", code)
	}
	// owner can remove by endpoint
	code, _ = do(t, f, "DELETE", Base+"/subscriptions?endpoint="+srv.srv.URL+"/push/abc", f.userToken, nil)
	if code != 204 {
		t.Fatalf("owner delete by endpoint: %d", code)
	}
}

func TestInboxNoticePushes(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	subscribe(t, f, srv, sub)
	id, dup, err := inbox.Publish(f.app, inbox.PublishInput{
		Collection: "users",
		Recipient:  f.user.Id,
		Kind:       "order.ready",
		Title:      "Your order is ready",
		Body:       "Front desk",
		Data:       json.RawMessage(`{"url":"/orders/19","order":19}`),
	}, "")
	if err != nil || dup {
		t.Fatal(err)
	}
	drainOne(t, f.app)
	got := srv.received()
	if len(got) != 1 {
		t.Fatalf("expected push: %v", got)
	}
	p := got[0]
	if p["title"] != "NovaBase" || p["url"] != nil || p["tag"] != "inbox-"+id || p["data"].(map[string]any)["noticeId"] != id {
		t.Fatalf("payload: %v", p)
	}
}

func TestInboxNoticePushOptOut(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	subscribe(t, f, srv, sub)
	_, _, err := inbox.Publish(f.app, inbox.PublishInput{
		Collection: "users", Recipient: f.user.Id, Kind: "quiet", Title: "Silent",
		Data: json.RawMessage(`{"push":false}`),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	found, err := workOne(context.Background(), f.app)
	if err != nil || found || srv.callCount() != 0 {
		t.Fatal("opted-out notice pushed")
	}
}

func TestUserDeleteCleansUp(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	subscribe(t, f, srv, sub)
	if err := f.app.Delete(f.user); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.app.DB().Select("count(*)").From(subsTable).Row(&n); err != nil || n != 0 {
		t.Fatalf("subs left: %d %v", n, err)
	}
}

func TestSweepExpired(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	past := time.Now().Add(-time.Hour).UnixMilli()
	code, out := do(t, f, "POST", Base+"/subscriptions", f.userToken, map[string]any{
		"endpoint":       srv.srv.URL + "/push/old",
		"keys":           map[string]string{"p256dh": sub.pubB64, "auth": sub.authB64},
		"expirationTime": past,
	})
	if code != 200 {
		t.Fatalf("subscribe: %d %v", code, out)
	}
	sweepExpired(f.app)
	var n int
	if err := f.app.DB().Select("count(*)").From(subsTable).Row(&n); err != nil || n != 0 {
		t.Fatalf("expired subscription left: %d %v", n, err)
	}
}

func TestVapidKeyAndRotate(t *testing.T) {
	f := setup(t)
	code, out := do(t, f, "GET", Base+"/vapid-key", "", nil)
	if code != 200 {
		t.Fatalf("vapid-key: %d", code)
	}
	pub, _ := out["publicKey"].(string)
	raw, err := base64.RawURLEncoding.DecodeString(pub)
	if err != nil || len(raw) != 65 || raw[0] != 4 {
		t.Fatalf("public key: %v", pub)
	}
	code, out = do(t, f, "POST", Base+"/vapid/rotate", f.adminToken, map[string]any{})
	if code != 200 {
		t.Fatalf("rotate: %d %v", code, out)
	}
	if out["publicKey"] == pub {
		t.Fatal("rotate kept the same key")
	}
}

func TestServiceWorkerServed(t *testing.T) {
	f := setup(t)
	req := httptest.NewRequest("GET", "/nb-push-sw.js", nil)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "pushsubscriptionchange") {
		t.Fatalf("service worker: %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("content type: %v", rec.Header())
	}
}

func TestEncryptRejectsOversize(t *testing.T) {
	sub := newTestSub(t)
	pub, _ := base64.RawURLEncoding.DecodeString(sub.pubB64)
	if _, err := encryptPlain(pub, sub.auth, make([]byte, maxPlaintext+1)); !errors.Is(err, errPayload) {
		t.Fatalf("oversize: %v", err)
	}
}

func drainOne(t *testing.T, app core.App) {
	t.Helper()
	found, err := workOne(context.Background(), app)
	if err != nil || !found {
		t.Fatalf("worker did not dispatch: %v %v", found, err)
	}
}
