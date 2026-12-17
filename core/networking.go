package core

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/segz7448/novabase/tools/networking"
)

const outboundStoreKey = "@novaOutboundNetworking"

type outboundState struct {
	transport    *http.Transport
	transportFor *networking.Resolver
	mu           sync.Mutex
	android      bool
	cfg          networking.Config
	resolver     *networking.Resolver
	smtpTarget   string
	smtp         SMTPReachability
}

type SMTPReachability struct {
	Status    string     `json:"status"`
	CheckedAt *time.Time `json:"checkedAt"`
}

func appOutbound(app App) *outboundState {
	return app.Store().GetOrSet(outboundStoreKey, func() any { return &outboundState{android: networking.DetectAndroid()} }).(*outboundState)
}

func (s *Settings) outboundConfigs() (networking.Config, SMTPConfig) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.DNS
	c.Resolvers = slices.Clone(c.Resolvers)
	if c.Enabled != nil {
		v := *c.Enabled
		c.Enabled = &v
	}
	return c, s.SMTP
}

// OutboundResolver returns the shared application resolver for additional clients.
func OutboundResolver(app App) *networking.Resolver {
	state := appOutbound(app)
	c, _ := app.Settings().outboundConfigs()
	state.mu.Lock()
	defer state.mu.Unlock()
	old := state.cfg
	enabled := func(p *bool) int {
		if p == nil {
			return -1
		}
		if *p {
			return 1
		}
		return 0
	}
	if state.resolver == nil || enabled(c.Enabled) != enabled(old.Enabled) || c.Mode != old.Mode || c.TimeoutMS != old.TimeoutMS || c.CacheTTLCapSeconds != old.CacheTTLCapSeconds || !slices.Equal(c.Resolvers, old.Resolvers) {
		state.cfg = c
		state.resolver = networking.New(c, state.android)
	}
	return state.resolver
}

// OutboundHTTPClient injects the same name resolution into app-owned HTTP
// traffic. System mode preserves the default transport, including proxies.
func OutboundHTTPClient(app App, timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: outboundHTTPTransport{app}}
}

type outboundHTTPTransport struct{ app App }

func (t outboundHTTPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := OutboundResolver(t.app)
	s := appOutbound(t.app)
	s.mu.Lock()
	if s.transportFor != r {
		if s.transport != nil {
			s.transport.CloseIdleConnections()
		}
		s.transport = nil
		s.transportFor = r
		if !r.UsesSystemResolver() {
			base, ok := http.DefaultTransport.(*http.Transport)
			if ok {
				s.transport = base.Clone()
			} else {
				s.transport = &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second}
			}
			s.transport.DialContext = r.DialContext
		}
	}
	local := s.transport
	s.mu.Unlock()
	if local == nil {
		return http.DefaultTransport.RoundTrip(req)
	}
	return local.RoundTrip(req)
}

// InstallAndroidDNS installs the app resolver for standard-library outbound
// clients in the standalone Android CLI. Call once before starting goroutines.
// Embedded applications can use OutboundResolver without changing globals.
func InstallAndroidDNS(app App) {
	if !appOutbound(app).android {
		return
	}
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		return OutboundResolver(app).DialDNS(ctx, network, address)
	}}
}

func OutboundDiagnostics(app App) (networking.Status, SMTPReachability) {
	state := appOutbound(app)
	_, cfg := app.Settings().outboundConfigs()
	dns := OutboundResolver(app).Status()
	if !cfg.Enabled {
		return dns, SMTPReachability{Status: "disabled"}
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.smtpTarget != smtpIdentity(cfg) || state.smtp.CheckedAt == nil {
		return dns, SMTPReachability{Status: "unknown"}
	}
	if time.Since(*state.smtp.CheckedAt) > 15*time.Minute {
		return dns, SMTPReachability{Status: "stale", CheckedAt: state.smtp.CheckedAt}
	}
	return dns, state.smtp
}

func smtpIdentity(cfg SMTPConfig) string {
	return net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)) + ":" + cfg.LocalName + ":" + strconv.FormatBool(cfg.TLS)
}

func smtpCheckReporter(app App, cfg SMTPConfig) func(bool) {
	return func(reachable bool) {
		state := appOutbound(app)
		state.mu.Lock()
		defer state.mu.Unlock()
		t := time.Now().UTC()
		status := "unreachable"
		if reachable {
			status = "reachable"
		}
		state.smtpTarget = smtpIdentity(cfg)
		state.smtp = SMTPReachability{Status: status, CheckedAt: &t}
	}
}
