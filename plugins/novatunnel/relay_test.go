package novatunnel

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

const testHost = "one.example.test"

func makeTestTLS(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: testHost}, DNSNames: []string{testHost, "two.example.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

func TestRelayEndToEnd(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/socket" {
			websocket.Handler(func(ws *websocket.Conn) {
				var msg string
				if websocket.Message.Receive(ws, &msg) == nil {
					_ = websocket.Message.Send(ws, "echo:"+msg)
				}
			}).ServeHTTP(w, r)
			return
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "body read failed", 400)
			return
		}
		w.Header().Add("Set-Cookie", "demo=abc; Domain=example.test; HttpOnly")
		_ = json.NewEncoder(w).Encode(map[string]string{"method": r.Method, "body": string(b), "path": r.URL.RequestURI(), "host": r.Host, "forwarded": r.Header.Get("X-Forwarded-For"), "realIP": r.Header.Get("X-Real-IP")})
	}))
	defer origin.Close()
	token, digest, err := NewCredential()
	if err != nil {
		t.Fatal(err)
	}
	_, digest2, err := NewCredential()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewRelay([]Route{{Host: testHost, TokenSHA256: digest}, {Host: "two.example.test", TokenSHA256: digest}}); err == nil {
		t.Fatal("same token accepted for both origins")
	}
	r, err := NewRelay([]Route{{Host: testHost, TokenSHA256: digest}, {Host: "two.example.test", TokenSHA256: digest2}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(r)
	cert, roots := makeTestTLS(t)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()
	defer r.Close()
	addr := server.Listener.Addr().String()
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}, DialContext: func(ctx context.Context, netw, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, netw, addr)
	}}}
	defer client.CloseIdleConnections()
	request := func(method, host, path, body string, headers map[string]string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, "https://"+host+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range headers {
			if k == "Host" {
				req.Host = v
			} else {
				req.Header.Set(k, v)
			}
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		b, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response, b
	}
	if res, _ := request("GET", testHost, "/", "", nil); res.StatusCode != 503 {
		t.Fatalf("idle status %d", res.StatusCode)
	}
	if res, _ := request("GET", testHost, "/", "", map[string]string{"Host": "two.example.test"}); res.StatusCode != 421 {
		t.Fatalf("SNI mismatch status %d", res.StatusCode)
	}
	if res, _ := request("GET", "two.example.test", controlPath, "", map[string]string{"Connection": "Upgrade", "Upgrade": protocol, "Authorization": "Bearer " + token}); res.StatusCode != 401 {
		t.Fatalf("cross-origin token status %d", res.StatusCode)
	}
	c := Connector{RelayURL: "https://" + testHost, Target: strings.TrimPrefix(origin.URL, "http://"), Token: token, Slots: 4, RootCAs: roots, OnError: func(err error) { t.Log(err) }}
	u, err := c.validate()
	if err != nil {
		t.Fatal(err)
	}
	for _, badTarget := range []string{"localhost:8090", "192.168.1.2:8090", "[fe80::1%eth0]:8090", "127.0.0.1:0"} {
		bad := c
		bad.Target = badTarget
		if _, err := bad.validate(); err == nil {
			t.Errorf("accepted unsafe target %s", badTarget)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { c.run(ctx, u, addr); close(stopped) }()
	defer func() { cancel(); <-stopped }()
	until := time.Now().Add(3 * time.Second)
	for {
		route := r.routes[testHost]
		route.mu.Lock()
		n := len(route.idle)
		route.mu.Unlock()
		if n == c.Slots {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("only %d parked slots", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if res, _ := request("GET", "two.example.test", "/", "", nil); res.StatusCode != 503 {
		t.Fatal("used a different origin's connector")
	}
	if res, _ := request("TRACE", testHost, "/", "", nil); res.StatusCode != 405 {
		t.Fatalf("TRACE status %d", res.StatusCode)
	}
	res, b := request("POST", testHost, "/nested/orders?limit=2", "hello tunnel", map[string]string{"X-Forwarded-For": "10.0.0.8", "X-Real-IP": "10.0.0.8"})
	var observed map[string]string
	if res.StatusCode != 200 || json.Unmarshal(b, &observed) != nil {
		t.Fatalf("proxy got %d %s", res.StatusCode, b)
	}
	if observed["path"] != "/nested/orders?limit=2" || observed["body"] != "hello tunnel" || observed["method"] != "POST" || observed["host"] != testHost || observed["forwarded"] != "127.0.0.1" || observed["realIP"] != "" {
		t.Fatalf("unexpected request: %#v", observed)
	}
	if cookies := res.Cookies(); len(cookies) != 1 || cookies[0].Domain != "" || !cookies[0].Secure {
		t.Fatalf("cookie not isolated: %#v", res.Header.Values("Set-Cookie"))
	}
	wsCfg, err := websocket.NewConfig("wss://"+testHost+"/socket", "https://"+testHost)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := tls.Dial("tcp", addr, &tls.Config{ServerName: testHost, RootCAs: roots})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	ws, err := websocket.NewClient(wsCfg, conn)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	if err := websocket.Message.Send(ws, "socket test"); err != nil {
		t.Fatal(err)
	}
	var message string
	if err := websocket.Message.Receive(ws, &message); err != nil || message != "echo:socket test" {
		t.Fatalf("websocket echo: %s, %v", message, err)
	}
	cancel()
	<-stopped
	r.Close()
	if res, _ := request("GET", testHost, "/", "", nil); res.StatusCode != 503 {
		t.Fatalf("closed relay status %d", res.StatusCode)
	}
}

func TestConnectorRequiresValidHTTPSAndLoopback(t *testing.T) {
	key, _, err := NewCredential()
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"http://one.example.test", "https://user@example.test", "https://one.example.test/path", "https://one.example.test?x=1", "https://127.0.0.1"} {
		c := Connector{RelayURL: raw, Target: "127.0.0.1:1", Token: key, Slots: 2}
		if _, err := c.validate(); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	u, err := (Connector{RelayURL: "https://one.example.test:443", Target: "[::1]:1", Token: key, Slots: 1}).validate()
	if err != nil || u.Host != "one.example.test:443" || u.Scheme != "https" {
		t.Fatalf("valid URL rejected: %v", err)
	}
}
