// Package novatunnel publishes an explicitly configured loopback HTTP app on
// its own HTTPS origin using an outbound-only connector. It is not a VPN or a
// general-purpose TCP proxy.
package novatunnel

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	controlPath = "/.novabase/connector"
	protocol    = "novatunnel-v1"
	maxSlots    = 32
	idleTime    = 45 * time.Second
	sessionTime = 30 * time.Minute
	maxBody     = 16 << 20
)

var hostnameRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)
var errOffline = errors.New("no NovaTunnel connector ready")

// Route maps one public hostname to an independent pool of connectors. Store
// the SHA-256 of a cryptographically random token, not the token itself.
type Route struct {
	Host        string `json:"host"`
	TokenSHA256 string `json:"tokenSha256"`
}

// Relay owns one independent HTTPS origin per route. Use only with a dedicated
// listener that does not expose the NovaBase admin or other services.
type Relay struct {
	routes map[string]*route
}

type route struct {
	token  [sha256.Size]byte
	mu     sync.Mutex
	closed bool
	idle   map[*slot]struct{}
	all    map[*slot]struct{}
	proxy  *httputil.ReverseProxy
}

type slot struct {
	net.Conn
	reader *bufio.Reader
	owner  *route
	ready  time.Time
	timer  *time.Timer // guarded by owner.mu
}

func (s *slot) Read(p []byte) (int, error) { return s.reader.Read(p) }
func (s *slot) Close() error {
	s.owner.mu.Lock()
	delete(s.owner.idle, s)
	if s.timer != nil {
		s.timer.Stop()
	}
	delete(s.owner.all, s)
	s.owner.mu.Unlock()
	return s.Conn.Close()
}

func normalizeHost(s string) string {
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	return strings.ToLower(strings.TrimSuffix(s, "."))
}

// NewRelay validates a fixed set of hosts. Empty lists, wildcard hostnames and
// duplicate hosts or credentials are rejected.
func NewRelay(routes []Route) (*Relay, error) {
	if len(routes) == 0 || len(routes) > 64 {
		return nil, errors.New("configure 1 to 64 tunnel hosts")
	}
	r := &Relay{routes: make(map[string]*route, len(routes))}
	keys := map[[sha256.Size]byte]bool{}
	for _, config := range routes {
		host := normalizeHost(config.Host)
		if len(host) > 253 || !hostnameRE.MatchString(host) || !strings.EqualFold(host, config.Host) || net.ParseIP(host) != nil {
			return nil, fmt.Errorf("invalid tunnel hostname %q", config.Host)
		}
		if r.routes[host] != nil {
			return nil, fmt.Errorf("duplicate tunnel hostname %s", host)
		}
		key, err := hex.DecodeString(config.TokenSHA256)
		if err != nil || len(key) != sha256.Size {
			return nil, fmt.Errorf("invalid token digest for %s", host)
		}
		t := &route{idle: map[*slot]struct{}{}, all: map[*slot]struct{}{}}
		copy(t.token[:], key)
		if keys[t.token] {
			return nil, errors.New("tunnel hosts must use independent tokens")
		}
		keys[t.token] = true
		transport := &http.Transport{
			DialContext: t.dial, DisableKeepAlives: true, DisableCompression: true,
			ResponseHeaderTimeout: 60 * time.Second, MaxResponseHeaderBytes: 64 << 10,
		}
		t.proxy = &httputil.ReverseProxy{
			Transport: transport,
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(&url.URL{Scheme: "http", Host: host})
				pr.Out.Host = pr.In.Host
				// Remove alternate trust headers as well as the Forwarded and
				// X-Forwarded-{For,Host,Proto} already stripped by ReverseProxy.
				pr.Out.Header.Del("X-Real-IP")
				pr.Out.Header.Del("X-Forwarded-Port")
				pr.Out.Header.Del("X-Forwarded-Server")
				pr.SetXForwarded()
			},
			ModifyResponse: func(resp *http.Response) error {
				// An app cannot use this origin to set cookies on sibling hosts.
				// Rebuild only valid Set-Cookie values with no Domain attribute.
				cookies := resp.Cookies()
				resp.Header.Del("Set-Cookie")
				for _, c := range cookies {
					c.Domain = ""
					c.Secure = true
					resp.Header.Add("Set-Cookie", c.String())
				}
				resp.Header.Del("Alt-Svc")
				resp.Header.Del("Clear-Site-Data")
				return nil
			},
			ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
				if errors.Is(err, errOffline) {
					w.Header().Set("Retry-After", "2")
					http.Error(w, "Tunnel connector not ready", http.StatusServiceUnavailable)
					return
				}
				var tooBig *http.MaxBytesError
				if errors.As(err, &tooBig) {
					http.Error(w, "Request too large", http.StatusRequestEntityTooLarge)
					return
				}
				http.Error(w, "Tunnel origin unavailable", http.StatusBadGateway)
			},
		}
		r.routes[host] = t
	}
	return r, nil
}

func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	host := normalizeHost(req.Host)
	t := r.routes[host]
	if req.TLS == nil || normalizeHost(req.TLS.ServerName) != host || t == nil {
		http.Error(w, "Unknown tunnel origin", http.StatusMisdirectedRequest)
		return
	}
	if req.URL.Path == controlPath {
		t.connect(w, req)
		return
	}
	if req.Method == http.MethodConnect || req.Method == http.MethodTrace || req.URL.IsAbs() ||
		(req.Header.Get("Upgrade") != "" && !strings.EqualFold(req.Header.Get("Upgrade"), "websocket")) {
		http.Error(w, "Unsupported request", http.StatusMethodNotAllowed)
		return
	}
	if req.ContentLength > maxBody {
		http.Error(w, "Request too large", http.StatusRequestEntityTooLarge)
		return
	}
	req.Body = http.MaxBytesReader(w, req.Body, maxBody)
	t.proxy.ServeHTTP(w, req)
}

func (t *route) connect(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet || req.URL.RawQuery != "" || req.ContentLength != 0 || len(req.TransferEncoding) != 0 ||
		req.ProtoMajor != 1 || !headerToken(req.Header.Values("Connection"), "upgrade") || !strings.EqualFold(req.Header.Get("Upgrade"), protocol) {
		http.Error(w, "Unsupported connector request", http.StatusBadRequest)
		return
	}
	kind, key, _ := strings.Cut(req.Header.Get("Authorization"), " ")
	derived := sha256.Sum256([]byte(key))
	if !strings.EqualFold(kind, "Bearer") || !validToken(key) || subtle.ConstantTimeCompare(t.token[:], derived[:]) != 1 {
		http.Error(w, "Connector not authorized", http.StatusUnauthorized)
		return
	}
	t.mu.Lock()
	if t.closed || len(t.all) >= maxSlots {
		t.mu.Unlock()
		http.Error(w, "Tunnel slots full", http.StatusTooManyRequests)
		return
	}
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.mu.Unlock()
		http.Error(w, "Upgrade not available", http.StatusServiceUnavailable)
		return
	}
	s := &slot{Conn: conn, reader: rw.Reader, owner: t}
	t.all[s] = struct{}{}
	t.mu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+protocol+"\r\n\r\n"); err != nil {
		_ = s.Close()
		return
	}
	if err := rw.Flush(); err != nil {
		_ = s.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		_ = s.Close()
		return
	}
	s.ready = time.Now()
	t.idle[s] = struct{}{}
	s.timer = time.AfterFunc(idleTime-rand.N(8*time.Second), func() {
		t.mu.Lock()
		_, expired := t.idle[s]
		delete(t.idle, s)
		t.mu.Unlock()
		if expired {
			_ = s.Close()
		}
	})
	t.mu.Unlock()
}

func (t *route) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	t.mu.Lock()
	var s *slot
	// Prefer the newest slot to make recovery after a link loss faster. The
	// connector never writes before activation, so this cannot replay a request.
	for candidate := range t.idle {
		if s == nil || candidate.ready.After(s.ready) {
			s = candidate
		}
	}
	if s != nil {
		delete(t.idle, s)
		s.timer.Stop()
	}
	t.mu.Unlock()
	if s == nil {
		return nil, errOffline
	}
	_ = s.SetDeadline(time.Now().Add(sessionTime))
	return s, nil
}

// Close releases parked and forwarding connections, including HTTP upgrades.
func (r *Relay) Close() {
	for _, t := range r.routes {
		t.mu.Lock()
		t.closed = true
		all := make([]*slot, 0, len(t.all))
		for s := range t.all {
			all = append(all, s)
		}
		t.mu.Unlock()
		for _, s := range all {
			_ = s.Close()
		}
	}
}

func headerToken(values []string, wanted string) bool {
	for _, s := range values {
		for item := range strings.SplitSeq(s, ",") {
			if strings.EqualFold(strings.TrimSpace(item), wanted) {
				return true
			}
		}
	}
	return false
}

func validToken(key string) bool {
	if len(key) != 64 {
		return false
	}
	_, err := hex.DecodeString(key)
	return err == nil
}
