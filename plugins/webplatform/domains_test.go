package webplatform

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
	"golang.org/x/crypto/acme/autocert"
)

type fakeDNS struct {
	txt       map[string][]string
	cname     map[string]string
	addresses map[string][]netip.Addr
	temporary bool
}

func dnsGone(name string) error { return &net.DNSError{Name: name, IsNotFound: true, Err: "not found"} }
func (r fakeDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	if r.temporary {
		return nil, &net.DNSError{Name: name, IsTemporary: true, Err: "timeout"}
	}
	if v := r.txt[name]; v != nil {
		return v, nil
	}
	return nil, dnsGone(name)
}
func (r fakeDNS) LookupCNAME(_ context.Context, name string) (string, error) {
	return r.cname[name], nil
}
func (r fakeDNS) LookupNetIP(_ context.Context, _ string, name string) ([]netip.Addr, error) {
	if v := r.addresses[name]; v != nil {
		return v, nil
	}
	return nil, dnsGone(name)
}

func TestDNSProof(t *testing.T) {
	ctx := context.Background()
	origin := netip.MustParseAddr("192.0.2.5")
	extra := netip.MustParseAddr("2001:db8::5")
	host := "shop.example.test"
	r := fakeDNS{txt: map[string][]string{}, cname: map[string]string{}, addresses: map[string][]netip.Addr{}}
	d := domainsNew(domainConfig{target: "ingress.example.test", addresses: []netip.Addr{origin}}, "", r)
	claim := domain{Host: host, Token: "test-token"}
	dnsTxt := "_novabase." + host + "."
	if reason, definite := d.verifyDNS(ctx, claim); reason == "" || !definite {
		t.Fatalf("missing proof: %q %v", reason, definite)
	}
	r.txt[dnsTxt] = []string{"ignored", verificationPrefix + claim.Token}
	r.cname[host+"."] = "ingress.example.test."
	if reason, _ := d.verifyDNS(ctx, claim); reason != "" {
		t.Fatal(reason)
	}
	delete(r.cname, host+".")
	r.addresses[host+"."] = []netip.Addr{origin, extra}
	if reason, _ := d.verifyDNS(ctx, claim); !strings.Contains(reason, "At least one") {
		t.Fatal(reason)
	}
	r.addresses[host+"."] = []netip.Addr{origin}
	if reason, _ := d.verifyDNS(ctx, claim); reason != "" {
		t.Fatal(reason)
	}
	r.temporary = true
	d.resolver = r
	if reason, definite := d.verifyDNS(ctx, claim); reason == "" || definite {
		t.Fatalf("temporary DNS treated as definite: %q %v", reason, definite)
	}
	for _, input := range []string{"https://shop.example.test", "shop.example.test:80", "*.example.test", "127.0.0.1", "example.test..", ".example.test"} {
		if v, err := domainHost(input); err == nil {
			t.Errorf("accepted %q as %q", input, v)
		}
	}
	if v, err := domainHost("Bücher.example.test."); err != nil || v != "xn--bcher-kva.example.test" {
		t.Fatalf("IDNA: %q %v", v, err)
	}
}

func makeTestCert(t *testing.T, dir, fileHost, certHost string) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certInfo := &x509.Certificate{SerialNumber: big.NewInt(1992), Subject: pkix.Name{CommonName: certHost}, DNSNames: []string{certHost}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true}
	raw, err := x509.CreateCertificate(rand.Reader, certInfo, certInfo, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyRaw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fileHost+".crt.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fileHost+".key.pem"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyRaw}), 0600); err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestDomainHostingRouteAndTLS(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	tlsDir := t.TempDir()
	origin := netip.MustParseAddr("192.0.2.7")
	host := "shop.example.test"
	alias := "www.shop.example.test"
	resolver := fakeDNS{txt: map[string][]string{}, cname: map[string]string{}, addresses: map[string][]netip.Addr{host + ".": {origin}, alias + ".": {origin}}}
	cfg := domainConfig{target: "ingress.example.test", addresses: []netip.Addr{origin}, certDir: tlsDir}
	if err := register(app, "fallback.example.test", cfg, resolver); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	r.GET("/{path...}", func(e *core.RequestEvent) error { return e.JSON(200, map[string]string{"app": "main fallback"}) })
	// Build the real NovaBase router and same TLS callback without using a public
	// server or CA. The fake resolver supplies authoritative fixture outcomes.
	manager := &autocert.Manager{HostPolicy: autocert.HostWhitelist("admin.example.test")}
	tlsServer := &http.Server{TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		return nil, errors.New("original admin selector")
	}}}
	ev := &core.ServeEvent{App: app, Router: r, Server: tlsServer, CertManager: manager}
	if err = app.OnServe().Trigger(ev, func(e *core.ServeEvent) error { tlsServer.Handler, err = e.Router.BuildMux(); return err }); err != nil {
		t.Fatal(err)
	}
	admin, err := app.FindAuthRecordByEmail(core.CollectionNameSuperusers, "test@example.com")
	if err != nil {
		t.Fatal(err)
	}
	token, err := admin.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	req := func(method, host, path string, payload any, authed bool, status int) *httptest.ResponseRecorder {
		t.Helper()
		var input io.Reader
		if payload != nil {
			b, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			input = bytes.NewReader(b)
		}
		request := httptest.NewRequest(method, "http://"+host+path, input)
		if payload != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		if authed {
			request.Header.Set("Authorization", token)
		}
		actual := httptest.NewRecorder()
		tlsServer.Handler.ServeHTTP(actual, request)
		if actual.Code != status {
			t.Fatalf("%s %s%s: status %d, want %d: %s", method, host, path, actual.Code, status, actual.Body.String())
		}
		return actual
	}
	var z bytes.Buffer
	zw := zip.NewWriter(&z)
	entry, err := zw.Create("index.html")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = entry.Write([]byte("<h1>Verified hosting fixture</h1>")); err != nil {
		t.Fatal(err)
	}
	if err = zw.Close(); err != nil {
		t.Fatal(err)
	}
	web := "/api/novabase/web"
	aHost := "admin.example.test"
	settings := Settings{Redirects: []RedirectRule{{From: "/old", To: "/", Code: 308}}}
	req("POST", aHost, web, map[string]any{"name": "shop", "settings": settings}, true, 200)
	req("POST", aHost, web, map[string]any{"name": "other", "settings": Settings{}}, true, 200)
	stage, err := staging(app, "shop", "Live", z.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	req("POST", aHost, web+"/shop/activate", map[string]string{"release": stage.ID}, true, 200)
	req("GET", aHost, web+"/shop/domains", nil, false, 401)
	req("POST", aHost, web+"/shop/domains", map[string]string{"host": aHost, "tlsMode": "proxy"}, true, 400)
	type reply struct {
		Host   string
		Status string
		HTTPS  string
		DNS    map[string]any
	}
	parse := func(w *httptest.ResponseRecorder) reply {
		t.Helper()
		var v reply
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	claim := parse(req("POST", aHost, web+"/shop/domains", map[string]string{"host": host, "tlsMode": "imported"}, true, 201))
	if claim.Host != host || claim.Status != "pending" || claim.DNS["txtName"] != "_novabase."+host {
		t.Fatalf("bad claim: %+v", claim)
	}
	req("GET", host, "/", nil, false, 404)
	req("GET", host, "/_/", nil, false, 404)
	req("POST", aHost, web+"/shop/domains/"+host+"/check", map[string]string{}, true, 200)
	resolver.txt["_novabase."+host+"."] = []string{claim.DNS["txtValue"].(string)}
	makeTestCert(t, tlsDir, host, "wrong.example.test")
	verified := parse(req("POST", aHost, web+"/shop/domains/"+host+"/check", map[string]string{}, true, 200))
	if verified.Status != "verified" || !strings.Contains(verified.HTTPS, "does not cover") {
		t.Fatalf("verification did not report wrong certificate: %+v", verified)
	}
	rootCert := makeTestCert(t, tlsDir, host, host)
	verified = parse(req("POST", aHost, web+"/shop/domains/"+host+"/check", map[string]string{}, true, 200))
	if verified.HTTPS != "Certificate loaded for this hostname" {
		t.Fatal(verified.HTTPS)
	}
	home := req("GET", host, "/", nil, false, 200)
	if !strings.Contains(home.Body.String(), "Verified hosting fixture") {
		t.Fatal(home.Body.String())
	}
	req("GET", host, "/api/health", nil, false, 404)
	req("GET", host, "/_/", nil, false, 404)
	req("POST", host, "/", nil, false, 404)
	if w := req("GET", host, "/old", nil, false, 308); w.Header().Get("Location") != "/" {
		t.Fatal(w.Header())
	}
	if w := req("GET", "fallback.example.test", "/sites/shop/old", nil, false, 308); w.Header().Get("Location") != "/sites/shop/" {
		t.Fatal(w.Header())
	}
	req("POST", aHost, web+"/other/domains", map[string]string{"host": host, "tlsMode": "proxy"}, true, 409)
	a := parse(req("POST", aHost, web+"/shop/domains", map[string]string{"host": alias, "tlsMode": "proxy", "aliasTo": host}, true, 201))
	resolver.txt["_novabase."+alias+"."] = []string{a.DNS["txtValue"].(string)}
	req("GET", alias, "/", nil, false, 404)
	req("POST", aHost, web+"/shop/domains/"+alias+"/check", map[string]string{}, true, 200)
	if w := req("GET", alias, "/docs?s=abc", nil, false, 308); w.Header().Get("Location") != "https://"+host+"/docs?s=abc" {
		t.Fatal(w.Header())
	}
	live := httptest.NewUnstartedServer(tlsServer.Handler)
	live.TLS = tlsServer.TLSConfig
	live.StartTLS()
	defer live.Close()
	pool := x509.NewCertPool()
	pool.AddCert(rootCert)
	transport := &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, "tcp", live.Listener.Addr().String())
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 8 * time.Second}
	addr := url.URL{Scheme: "https", Host: host, Path: "/"}
	response, err := client.Get(addr.String())
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal(response.StatusCode)
	}
	req("DELETE", aHost, web+"/shop/domains/"+host, nil, true, 204)
	transport.CloseIdleConnections()
	if response, err = client.Get(addr.String()); err == nil {
		_ = response.Body.Close()
		t.Fatal("removed hostname still negotiated HTTPS")
	}
	req("GET", host, "/_/", nil, false, 404)
	req("GET", alias, "/docs", nil, false, 404)
	moved := parse(req("POST", aHost, web+"/other/domains", map[string]string{"host": host, "tlsMode": "proxy"}, true, 201))
	if moved.DNS["txtValue"] == claim.DNS["txtValue"] {
		t.Fatal("reuse of old TXT proof")
	}
	check := parse(req("POST", aHost, web+"/other/domains/"+host+"/check", map[string]string{}, true, 200))
	if check.Status != "needs_verification" {
		t.Fatal(fmt.Sprintf("old ownership was accepted: %+v", check))
	}
	req("GET", host, "/", nil, false, 404)
}

func TestDomainTLSOperatorOptIn(t *testing.T) {
	env := map[string]string{"NOVABASE_DOMAIN_TARGET": "ingress.example.test", "NOVABASE_DOMAIN_ACME_DIRECTORY": "https://ca.example.test/directory"}
	read := func(k string) string { return env[k] }
	if _, err := readDomainConfig(read); err == nil || !strings.Contains(err.Error(), "ACCEPT_TOS") {
		t.Fatal("unapproved CA configuration was accepted")
	}
	env["NOVABASE_DOMAIN_ACME_ACCEPT_TOS"] = "1"
	cfg, err := readDomainConfig(read)
	if err != nil || cfg.acmeDirectory != "https://ca.example.test/directory" {
		t.Fatalf("valid ACME setting: %+v %v", cfg, err)
	}
	appData := t.TempDir()
	inside := filepath.Join(appData, "imported-certs")
	if err := os.Mkdir(inside, 0700); err != nil {
		t.Fatal(err)
	}
	cfg.certDir = inside
	if err := cfg.validateCertDirectory(appData); err == nil {
		t.Fatal("accepted imported keys inside the backup directory")
	}
	cfg.certDir = t.TempDir()
	if err := cfg.validateCertDirectory(appData); err != nil {
		t.Fatal(err)
	}
}
