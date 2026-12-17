package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"software.sslmate.com/src/go-pkcs12"
)

func TestProjectAPNSSlotsAreEncryptedAndEnvironmentFenced(t *testing.T) {
	f := setup(t)
	newProjectTest(t, f, "ios-project")
	m := newProjectAppTest(t, f, "ios-project", "com.example.push", "ios")
	id := m["id"].(string)
	path := Base + "/projects/ios-project/apps/" + id + "/apns"
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyBody := map[string]string{"data": base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "teamId": "TEAM123456", "keyId": "KEY1234567"}
	if code, _ := do(t, f, "PUT", path+"/sandbox/key", f.adminToken, keyBody); code != 400 {
		t.Fatalf("accepted upload without encryption key: %d", code)
	}
	t.Setenv("NB_PUSH_STORAGE_KEY", strings.Repeat("p", 32))
	if code, _ := do(t, f, "PUT", path+"/sandbox/key", f.userToken, keyBody); code != 401 && code != 403 {
		t.Fatalf("app user uploaded credentials: %d", code)
	}
	if code, data := do(t, f, "PUT", path+"/sandbox/key", f.adminToken, keyBody); code != 200 || data["keyId"] != "KEY1234567" {
		t.Fatalf("dev key setup %d", code)
	}
	var stored string
	if err := f.app.DB().NewQuery(`SELECT encrypted FROM ` + apnsSlotTable + ` WHERE app_id={:id}`).Bind(dbx.Params{"id": id}).Row(&stored); err != nil || stored == "" || strings.Contains(stored, keyBody["data"]) {
		t.Fatal("credential not encrypted at rest")
	}
	_, slots := do(t, f, "GET", path, f.adminToken, nil)
	serialized, _ := json.Marshal(slots)
	if strings.Contains(string(serialized), keyBody["data"]) || len(slots["items"].([]any)) != 1 {
		t.Fatal("private upload was retrievable")
	}
	registration := map[string]string{"provider": "apns", "appId": id, "environment": "production", "token": strings.Repeat("ab", 32), "installationSecret": strings.Repeat("n", 43)}
	if code, _ := do(t, f, "POST", Base+"/devices", f.userToken, registration); code != 400 {
		t.Fatalf("production accepted development slot: %d", code)
	}
	registration["environment"] = "sandbox"
	code, registered := do(t, f, "POST", Base+"/devices", f.userToken, registration)
	if code != 200 {
		t.Fatalf("project dev registration %d %v", code, registered)
	}
	var profile string
	if err := f.app.DB().NewQuery(`SELECT profile FROM ` + deviceTable + ` WHERE id={:device}`).Bind(dbx.Params{"device": registered["id"]}).Row(&profile); err != nil || profile != slotProfile(id, "sandbox") {
		t.Fatalf("wrong APNs environment profile: %v", err)
	}
	a, err := loadMessagingApp(f.app, id)
	if err != nil {
		t.Fatal(err)
	}
	p, err := slotProvider(f.app, a, "sandbox")
	if err != nil || p.base != "https://api.sandbox.push.apple.com" || p.key == nil {
		t.Fatalf("could not load signing slot: %v", err)
	}
	if _, err := p.bearer(); err != nil {
		t.Fatal(err)
	}
	if code, _ := do(t, f, "DELETE", path+"/sandbox/key", f.adminToken, nil); code != 204 {
		t.Fatalf("remove key: %d", code)
	}
	if _, err := slotProvider(f.app, a, "sandbox"); err == nil {
		t.Fatal("deleted key still available")
	}
}

func TestAPNSProductionCertificateCanUseMutualTLSFixture(t *testing.T) {
	f := setup(t)
	t.Setenv("NB_PUSH_STORAGE_KEY", strings.Repeat("q", 32))
	newProjectTest(t, f, "cert-project")
	m := newProjectAppTest(t, f, "cert-project", "com.example.cert", "ios")
	id := m["id"].(string)
	path := Base + "/projects/cert-project/apps/" + id + "/apns/production/certificate"
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(190), Subject: pkix.Name{CommonName: "Apple Push Services: com.example.cert"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pfx, err := pkcs12.Modern.Encode(key, leaf, nil, "fixture-password")
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]string{"data": base64.StdEncoding.EncodeToString(pfx), "password": "wrong"}
	if code, _ := do(t, f, "PUT", path, f.adminToken, data); code != 400 {
		t.Fatalf("wrong certificate password accepted: %d", code)
	}
	data["password"] = "fixture-password"
	if code, _ := do(t, f, "PUT", path, f.adminToken, data); code != 200 {
		t.Fatalf("valid modern P12 not imported: %d", code)
	}
	a, err := loadMessagingApp(f.app, id)
	if err != nil {
		t.Fatal(err)
	}
	p, err := slotProvider(f.app, a, "production")
	if err != nil || p.base != "https://api.push.apple.com" || p.key != nil {
		t.Fatalf("production mTLS config unavailable: %v", err)
	}
	certs := p.client.Transport.(*http.Transport).TLSClientConfig.Certificates
	if len(certs) != 1 {
		t.Fatal("mTLS transport missing certificate")
	}
	var called atomic.Bool
	mock := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) != 1 || r.TLS.PeerCertificates[0].Subject.CommonName != leaf.Subject.CommonName || r.Header.Get("Authorization") != "" || r.ProtoMajor != 2 || r.Header.Get("apns-topic") != "com.example.cert" {
			t.Error("bad certificate request wire contract")
			w.WriteHeader(403)
			return
		}
		called.Store(true)
		w.WriteHeader(200)
	}))
	mock.EnableHTTP2 = true
	mock.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	mock.StartTLS()
	defer mock.Close()
	mockClient := mock.Client()
	mockClient.Transport.(*http.Transport).TLSClientConfig.Certificates = certs
	p.client = mockClient
	p.base = mock.URL
	if result := p.send(context.Background(), strings.Repeat("ab", 32), map[string]json.RawMessage{"title": json.RawMessage(`"fixture"`)}, SendOptions{TTL: 60}, time.Now().Add(time.Minute).UnixMilli(), newID()); result.Status != StatusAccepted || !called.Load() {
		t.Fatalf("mTLS contract failed: %+v", result)
	}
}
