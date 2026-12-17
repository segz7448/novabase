package webplatform

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/segz7448/novabase/core"
	"golang.org/x/crypto/acme"
)

// The fixture is a loopback ACME endpoint. It validates a real TLS-ALPN
// challenge handshake and signs the requested CSR; there are no CA calls to
// the internet, even when exercising auto-issuance and cached certificates.
func TestVerifiedACMEHandshake(t *testing.T) {
	const host = "custom.example.test"
	var nonce atomic.Int64
	var requests atomic.Int64
	var challenged atomic.Bool
	var issued atomic.Pointer[[]byte]
	var issuerURL, siteAddr string
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})
	issuerKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	issuerTemplate := &x509.Certificate{SerialNumber: big.NewInt(2026), Subject: pkix.Name{CommonName: "Local ACME fixture CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, issuerTemplate, issuerTemplate, &issuerKey.PublicKey, issuerKey)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	issuerHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Replay-Nonce", base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(nonce.Add(1), 10))))
		w.Header().Set("Content-Type", "application/json")
		jsonOut := func(code int, p any) { w.WriteHeader(code); _ = json.NewEncoder(w).Encode(p) }
		authz := func() map[string]any {
			status := "pending"
			if challenged.Load() {
				status = "valid"
			}
			return map[string]any{"status": status, "identifier": map[string]string{"type": "dns", "value": host}, "challenges": []any{map[string]string{"type": "tls-alpn-01", "url": issuerURL + "/challenge", "status": status, "token": "fixture_acme_token_abc"}}}
		}
		order := func() map[string]any {
			status := "pending"
			if challenged.Load() {
				status = "ready"
			}
			if issued.Load() != nil {
				status = "valid"
			}
			return map[string]any{"status": status, "identifiers": []any{map[string]string{"type": "dns", "value": host}}, "authorizations": []string{issuerURL + "/authz"}, "finalize": issuerURL + "/finalize", "certificate": issuerURL + "/cert"}
		}
		switch r.URL.Path {
		case "/directory":
			jsonOut(200, map[string]string{"newNonce": issuerURL + "/nonce", "newAccount": issuerURL + "/account", "newOrder": issuerURL + "/order-new"})
		case "/nonce":
			w.WriteHeader(200)
		case "/account":
			w.Header().Set("Location", issuerURL+"/account/1")
			jsonOut(201, map[string]string{"status": "valid"})
		case "/order-new":
			w.Header().Set("Location", issuerURL+"/order/1")
			jsonOut(201, order())
		case "/order/1":
			jsonOut(200, order())
		case "/authz":
			jsonOut(200, authz())
		case "/challenge":
			conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", siteAddr, &tls.Config{ServerName: host, NextProtos: []string{acme.ALPNProto}, InsecureSkipVerify: true}) // ephemeral challenge cert is self-signed by design
			if err != nil {
				t.Errorf("TLS challenge call: %v", err)
				w.WriteHeader(400)
				return
			}
			state := conn.ConnectionState()
			_ = conn.Close()
			valid := false
			oid := asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 1, 31}
			if state.NegotiatedProtocol == acme.ALPNProto && len(state.PeerCertificates) > 0 && state.PeerCertificates[0].VerifyHostname(host) == nil {
				for _, ext := range state.PeerCertificates[0].Extensions {
					if ext.Id.Equal(oid) && ext.Critical && len(ext.Value) > 32 {
						valid = true
						break
					}
				}
			}
			if !valid {
				t.Error("managed host missed the ACME challenge cert")
				w.WriteHeader(400)
				return
			}
			challenged.Store(true)
			jsonOut(200, map[string]string{"status": "valid", "type": "tls-alpn-01", "url": issuerURL + "/challenge"})
		case "/finalize":
			if !challenged.Load() {
				t.Error("finalization did not wait for challenge")
				w.WriteHeader(400)
				return
			}
			var signed struct {
				Payload string `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&signed); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			payload, err := base64.RawURLEncoding.DecodeString(signed.Payload)
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			var detail struct {
				CSR string `json:"csr"`
			}
			if err = json.Unmarshal(payload, &detail); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			csrDER, err := base64.RawURLEncoding.DecodeString(detail.CSR)
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			csr, err := x509.ParseCertificateRequest(csrDER)
			if err != nil || csr.CheckSignature() != nil || len(csr.DNSNames) != 1 || csr.DNSNames[0] != host {
				t.Errorf("bad CSR for test hostname: %v", err)
				w.WriteHeader(400)
				return
			}
			tmpl := &x509.Certificate{SerialNumber: big.NewInt(412), DNSNames: csr.DNSNames, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(12 * time.Hour), BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
			der, err := x509.CreateCertificate(rand.Reader, tmpl, issuer, csr.PublicKey, issuerKey)
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			issued.Store(&der)
			w.Header().Set("Location", issuerURL+"/order/1")
			jsonOut(200, order())
		case "/cert":
			der := issued.Load()
			if der == nil {
				w.WriteHeader(404)
				return
			}
			w.Header().Set("Content-Type", "application/pem-certificate-chain")
			_, _ = w.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: *der}))
		default:
			w.WriteHeader(404)
		}
	})
	issuerServer := httptest.NewTLSServer(issuerHandler)
	defer issuerServer.Close()
	issuerURL = issuerServer.URL
	d := domainsNew(domainConfig{target: "ingress.example.test", acmeDirectory: issuerURL + "/directory", acmeClient: issuerServer.Client()}, "", net.DefaultResolver)
	p := domain{Host: host, Site: "site", Token: "local-test-generation", TLSMode: "acme"}
	d.known[host] = p
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, "local ACME site") }))
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12, NextProtos: []string{acme.ALPNProto}}
	d.installTLS(&core.ServeEvent{App: app, Server: &http.Server{TLSConfig: cfg}})
	server.TLS = cfg
	siteAddr = server.Listener.Addr().String()
	server.StartTLS()
	defer server.Close()
	pool := x509.NewCertPool()
	pool.AddCert(issuer)
	transport := &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12, ClientSessionCache: tls.NewLRUClientSessionCache(8)}, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", siteAddr)
	}}
	defer transport.CloseIdleConnections()
	c := http.Client{Transport: transport, Timeout: 12 * time.Second}
	site := "https://" + host + "/"
	if resp, err := c.Get(site); err == nil {
		_ = resp.Body.Close()
		t.Fatal("unverified hostname negotiated TLS")
	}
	if requests.Load() != 0 {
		t.Fatal("contacted CA for an unverified hostname")
	}
	d.mu.Lock()
	p.VerifiedUntil = time.Now().Add(time.Hour).Unix()
	d.known[host] = p
	d.mu.Unlock()
	resp, err := c.Get(site)
	if err != nil {
		t.Fatal(err)
	}
	_, bodyErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if bodyErr != nil || resp.StatusCode != 200 || !challenged.Load() || !d.tlsCache.ready(p) {
		t.Fatal("certificate was not issued and served")
	}
	resumed, err := c.Get(site)
	if err != nil {
		t.Fatal(err)
	}
	_, bodyErr = io.ReadAll(resumed.Body)
	_ = resumed.Body.Close()
	if bodyErr != nil || resumed.TLS == nil || !resumed.TLS.DidResume {
		t.Fatal("fixture did not establish a resumable TLS session before detach")
	}
	transport.CloseIdleConnections()
	seen := requests.Load()
	d.mu.Lock()
	p.Removed = true
	d.known[host] = p
	d.mu.Unlock()
	if resp, err := c.Get(site); err == nil {
		_ = resp.Body.Close()
		t.Fatal("detached host served cached certificate")
	}
	if requests.Load() != seen || issued.Load() == nil || !strings.Contains(resp.Request.URL.Host, host) {
		t.Fatal("unexpected CA activity")
	}
	d.mu.Lock()
	p.Removed = false
	p.Token = "fresh-verification-after-transfer"
	d.known[host] = p
	d.mu.Unlock()
	newOwner, err := c.Get(site)
	if err != nil {
		t.Fatal(err)
	}
	_, bodyErr = io.ReadAll(newOwner.Body)
	_ = newOwner.Body.Close()
	if bodyErr != nil || newOwner.TLS == nil || newOwner.TLS.DidResume {
		t.Fatal("reattached hostname resumed the previous owner's TLS session")
	}
}
