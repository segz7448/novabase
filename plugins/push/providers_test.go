package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

func TestFCMHTTPV1Wire(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "fake-service-account.json")
	fake := map[string]string{"type": "service_account", "project_id": "novabase-fixture", "client_email": "push@example.test", "private_key_id": "rsa-key", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), "token_uri": "https://wrong.example.test"}
	raw, _ := json.Marshal(fake)
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var oauthRequests, sendRequests atomic.Int64
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			oauthRequests.Add(1)
			_ = r.ParseForm()
			check, err := jwt.Parse(r.Form.Get("assertion"), func(tk *jwt.Token) (any, error) { return &key.PublicKey, nil }, jwt.WithAudience(server.URL+"/token"), jwt.WithIssuer("push@example.test"), jwt.WithValidMethods([]string{"RS256"}))
			if err != nil || check.Header["kid"] != "rsa-key" || check.Claims.(jwt.MapClaims)["scope"] != "https://www.googleapis.com/auth/firebase.messaging" {
				t.Errorf("OAuth assertion invalid %v", err)
				w.WriteHeader(400)
				return
			}
			fmt.Fprint(w, `{"access_token":"fixture-access","token_type":"Bearer","expires_in":3600}`)
		case "/v1/projects/novabase-fixture/messages:send":
			if r.Header.Get("Authorization") != "Bearer fixture-access" {
				t.Error("missing access token")
			}
			var packet struct {
				Message struct {
					Token   string
					Data    map[string]string
					Android map[string]any
				} `json:"message"`
			}
			if err := json.NewDecoder(r.Body).Decode(&packet); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			if packet.Message.Token != "fixture-token" || packet.Message.Android["ttl"] != "0s" || packet.Message.Android["priority"] != "HIGH" || packet.Message.Android["collapse_key"] != "inbox" || packet.Message.Data["deliveryId"] != "delivery" {
				t.Errorf("incorrect FCM packet %+v", packet)
			}
			switch sendRequests.Add(1) {
			case 1:
				fmt.Fprint(w, `{"name":"projects/novabase-fixture/messages/123"}`)
			case 2:
				w.Header().Set("Retry-After", "120")
				w.WriteHeader(429)
				fmt.Fprint(w, `{"error":{"status":"RESOURCE_EXHAUSTED"}}`)
			case 3:
				w.WriteHeader(404)
				fmt.Fprint(w, `{"error":{"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`)
			default:
				w.WriteHeader(404)
				fmt.Fprint(w, `{"error":{"status":"NOT_FOUND"}}`)
			}
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	p, err := newFCM(server.Client(), file, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.oauth.TokenURL != "https://oauth2.googleapis.com/token" {
		t.Fatal("service account overrode OAuth token endpoint")
	}
	p.base = server.URL
	p.oauth.TokenURL = server.URL + "/token"
	content := map[string]json.RawMessage{"title": json.RawMessage(`"Order ready"`), "deliveryId": json.RawMessage(`"delivery"`)}
	options := SendOptions{TTL: 0, Urgency: "high", Topic: "inbox"}
	for i, status := range []string{StatusAccepted, StatusFailed, StatusGone, StatusFailed} {
		result := p.send(context.Background(), "fixture-token", content, options)
		if result.Status != status {
			t.Fatalf("case %d: %+v", i, result)
		}
		if i == 0 && result.ProviderID != "projects/novabase-fixture/messages/123" {
			t.Fatalf("provider ID: %+v", result)
		}
		if i == 1 && (!result.retry || result.retryAfter != 120*time.Second) {
			t.Fatalf("quota delay: %+v", result)
		}
	}
	if n := oauthRequests.Load(); n != 1 {
		t.Fatalf("OAuth reuse missed: %d", n)
	}
}

func TestAPNSHTTP2Wire(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "fake-apns.p8")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pemBytes}), 0600); err != nil {
		t.Fatal(err)
	}
	id := "0123456789abcdef0123456789abcdef"
	token := strings.Repeat("ab", 32)
	var requests atomic.Int64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("expected APNs HTTP/2, got %s", r.Proto)
		}
		if r.URL.Path != "/3/device/"+token {
			t.Error("incorrect APNs device path")
		}
		signed, err := jwt.Parse(strings.TrimPrefix(r.Header.Get("Authorization"), "bearer "), func(*jwt.Token) (any, error) { return &key.PublicKey, nil }, jwt.WithIssuer("TEAM123456"), jwt.WithIssuedAt(), jwt.WithValidMethods([]string{"ES256"}))
		if err != nil || signed.Header["kid"] != "KEY1234567" {
			t.Errorf("invalid APNs token: %v", err)
		}
		if r.Header.Get("apns-topic") != "com.example.novabase" || r.Header.Get("apns-push-type") != "alert" || r.Header.Get("apns-expiration") != "0" || r.Header.Get("apns-priority") != "10" || r.Header.Get("apns-collapse-id") != "orders" || r.Header.Get("apns-id") != "01234567-89ab-cdef-0123-456789abcdef" {
			t.Error("incorrect APNs headers")
		}
		var body struct {
			APS        struct{ Alert map[string]string } `json:"aps"`
			DeliveryID string                            `json:"deliveryId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.APS.Alert["title"] != "Order ready" || body.DeliveryID != id {
			t.Error("incorrect APNs body")
		}
		if requests.Add(1) == 1 {
			w.Header().Set("apns-id", r.Header.Get("apns-id"))
			w.WriteHeader(200)
			return
		}
		w.WriteHeader(410)
		fmt.Fprint(w, `{"reason":"Unregistered"}`)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	p, err := newAPNS(server.Client(), file, "TEAM123456", "KEY1234567", "com.example.novabase", "sandbox")
	if err != nil {
		t.Fatal(err)
	}
	if p.base != "https://api.sandbox.push.apple.com" {
		t.Fatal("wrong APNs environment")
	}
	p.base = server.URL
	for _, status := range []string{StatusAccepted, StatusGone} {
		content := map[string]json.RawMessage{"title": json.RawMessage(`"Order ready"`), "deliveryId": json.RawMessage(`"` + id + `"`)}
		if result := p.send(context.Background(), token, content, SendOptions{Urgency: "high", Topic: "orders"}, time.Now().Add(time.Minute).UnixMilli(), id); result.Status != status {
			t.Fatalf("expected %s, got %+v", status, result)
		}
	}
}

func TestNativeOwnershipAndReceiptLadder(t *testing.T) {
	f := setup(t)
	t.Setenv("NB_PUSH_STORAGE_KEY", strings.Repeat("k", 32))
	const rawToken = "fixture-token-of-the-installation"
	body := map[string]string{"provider": "fcm", "token": rawToken, "installationSecret": strings.Repeat("a", 43)}
	if code, _ := do(t, f, "POST", Base+"/devices", f.userToken, body); code != 403 {
		t.Fatalf("native not off by default: %d", code)
	}
	f.app.Store().Set("novabase.push.providers", &providerSet{collection: "users", fcm: &fcmProvider{project: "fixture"}})
	code, res := do(t, f, "POST", Base+"/devices", f.userToken, body)
	if code != 200 {
		t.Fatalf("register %d %v", code, res)
	}
	id := res["id"].(string)
	if _, ok := res["token"]; ok {
		t.Fatal("token exposed")
	}
	var stored string
	if err := f.app.DB().NewQuery(`SELECT target FROM ` + deviceTable + ` WHERE id={:id}`).Bind(dbx.Params{"id": id}).Row(&stored); err != nil || stored == rawToken {
		t.Fatalf("token not encrypted: %v", err)
	}
	user := core.NewRecord(f.user.Collection())
	user.Set("email", "second@example.test")
	user.SetPassword("password-0123456789")
	if err := f.app.Save(user); err != nil {
		t.Fatal(err)
	}
	other, err := user.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	body["installationSecret"] = strings.Repeat("b", 43)
	if code, _ := do(t, f, "POST", Base+"/devices", other, body); code != 409 {
		t.Fatalf("registration stolen: %d", code)
	}
	summary, err := Send(f.app, SendInput{Collection: "users", Recipient: f.user.Id, Title: "hello"}, "native-1")
	if err != nil || summary.Pending != 1 {
		t.Fatalf("native job: %+v %v", summary, err)
	}
	row, err := nextClaim(f.app, time.Now().UnixMilli())
	if err != nil || row.Device != id {
		t.Fatalf("native claim: %+v %v", row, err)
	}
	if err := completeClaim(f.app, row, DeliveryResult{Status: StatusAccepted, HTTPStatus: 200}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	receipt := map[string]string{"event": "received", "deliveryId": row.ID, "deviceId": row.Device}
	if code, _ := do(t, f, "POST", Base+"/receipts", other, receipt); code != 404 {
		t.Fatalf("cross-account receipt %d", code)
	}
	if code, _ := do(t, f, "POST", Base+"/receipts", f.userToken, receipt); code != 204 {
		t.Fatalf("receipt %d", code)
	}
	_, data := do(t, f, "GET", Base+"/deliveries", f.adminToken, nil)
	delivery := data["items"].([]any)[0].(map[string]any)
	if delivery["status"] != StatusAccepted || delivery["appReceivedMs"] == nil || delivery["openedMs"] != nil {
		t.Fatalf("receipt states conflated: %v", delivery)
	}
	body["installationSecret"] = strings.Repeat("a", 43)
	code, rot := do(t, f, "POST", Base+"/devices", other, body)
	if code != 200 || rot["id"] == id {
		t.Fatalf("shared-device switch did not fence old binding %d %v", code, rot)
	}
	if code, _ := do(t, f, "POST", Base+"/receipts", f.userToken, receipt); code != 404 {
		t.Fatalf("old binding still usable: %d", code)
	}
}
