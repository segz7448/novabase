// Package networking owns NovaBase's outbound name resolution and dial policy.
package networking

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const cacheLimit = 256

var publicResolvers = []string{"1.1.1.1", "8.8.8.8", "9.9.9.9"}
var platformResolver = net.DefaultResolver

// Config is persisted with the application settings. Zero values use defaults.
type Config struct {
	Enabled            *bool    `json:"enabled" form:"enabled"`
	Mode               string   `json:"mode" form:"mode"`
	Resolvers          []string `json:"resolvers" form:"resolvers"`
	TimeoutMS          int      `json:"timeoutMs" form:"timeoutMs"`
	CacheTTLCapSeconds int      `json:"cacheTtlCapSeconds" form:"cacheTtlCapSeconds"`
}

func (c Config) Validate() error {
	if c.Mode != "" && c.Mode != "auto" && c.Mode != "manual" {
		return errors.New("mode must be auto or manual")
	}
	if c.Mode == "manual" && len(c.Resolvers) == 0 || len(c.Resolvers) > 8 {
		return errors.New("manual DNS requires one to eight resolvers")
	}
	if c.TimeoutMS != 0 && (c.TimeoutMS < 250 || c.TimeoutMS > 15000) {
		return errors.New("timeoutMs must be 250 to 15000")
	}
	if c.CacheTTLCapSeconds < 0 || c.CacheTTLCapSeconds > 600 {
		return errors.New("cacheTtlCapSeconds must be 0 to 600")
	}
	for _, a := range c.Resolvers {
		if _, err := resolverAddr(a); err != nil {
			return err
		}
	}
	return nil
}

func resolverAddr(s string) (string, error) {
	if ip, err := netip.ParseAddr(s); err == nil && !ip.IsUnspecified() && !ip.IsMulticast() {
		return netip.AddrPortFrom(ip, 53).String(), nil
	}
	if a, err := netip.ParseAddrPort(s); err == nil && a.Port() > 0 && !a.Addr().IsUnspecified() && !a.Addr().IsMulticast() {
		return a.String(), nil
	}
	return "", errors.New("DNS resolver must be an IP address, optionally with a port")
}

func DetectAndroid() bool {
	if runtime.GOOS == "android" || os.Getenv("NOVABASE_ANDROID") == "1" {
		return true
	}
	if runtime.GOOS != "linux" {
		return false
	}
	if info, err := os.Stat("/dev/socket/dnsproxyd"); err == nil && info.Mode()&os.ModeSocket != 0 {
		return true
	}
	kernel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return strings.Contains(strings.ToLower(string(kernel)), "android")
}

type Status struct {
	ConfiguredMode       string     `json:"configuredMode"`
	Enabled              bool       `json:"enabled"`
	Mode                 string     `json:"mode"`
	Android              bool       `json:"android"`
	LastSuccessfulLookup *time.Time `json:"lastSuccessfulLookup"`
	LastFailureReason    string     `json:"lastFailureReason"`
	CacheSize            int        `json:"cacheSize"`
}

type cached struct {
	packet  []byte
	expires time.Time
}
type endpoint struct{ network, address string }

// Resolver provides a Go resolver with a custom DNS dialer, and an ordinary
// dialer retaining Go's address-family racing and context cancellation.
type Resolver struct {
	android         bool
	config          Config
	mode            string
	addresses       []string
	timeout, ttlCap time.Duration
	native          string
	resolver        *net.Resolver
	dial            func(context.Context, string, string) (net.Conn, error)

	mu         sync.Mutex
	lastOK     time.Time
	lastError  string
	cache      map[dnsmessage.Question]cached
	stamp      string
	checked    time.Time
	generation uint64
}

func New(config Config, android bool) *Resolver {
	// Invalid on-disk data never makes startup fail or widens an explicit mode.
	// Validation rejects it at the API boundary. An invalid runtime policy fails closed.
	r := &Resolver{android: android, config: config, mode: "invalid", timeout: 4 * time.Second, ttlCap: 60 * time.Second,
		native: "/dev/socket/dnsproxyd", dial: (&net.Dialer{}).DialContext, cache: make(map[dnsmessage.Question]cached)}
	if config.Validate() == nil {
		switch {
		case config.Enabled != nil && !*config.Enabled && android:
			r.mode = "android-system"
		case config.Enabled != nil && !*config.Enabled:
			r.mode = "system"
		case config.Mode == "manual":
			r.mode = "manual"
		case android:
			r.mode = "android-auto"
		default:
			r.mode = "system"
		}
		if config.TimeoutMS != 0 {
			r.timeout = time.Duration(config.TimeoutMS) * time.Millisecond
		}
		if config.CacheTTLCapSeconds != 0 {
			r.ttlCap = time.Duration(config.CacheTTLCapSeconds) * time.Second
		}
		raw := config.Resolvers
		if len(raw) == 0 && r.mode == "android-auto" {
			raw = publicResolvers
		}
		for _, a := range raw {
			normalized, _ := resolverAddr(a)
			if !slices.Contains(r.addresses, normalized) {
				r.addresses = append(r.addresses, normalized)
			}
		}
	}
	if r.mode == "system" {
		r.resolver = platformResolver
	} else {
		r.resolver = &net.Resolver{PreferGo: true, Dial: r.DialDNS}
	}
	return r
}

// UsesSystemResolver reports whether outbound clients should use normal platform DNS.
func (r *Resolver) UsesSystemResolver() bool { return r.mode == "system" }

func (r *Resolver) Status() Status {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(now)
	configuredMode := r.config.Mode
	if configuredMode == "" {
		configuredMode = "auto"
	}
	result := Status{ConfiguredMode: configuredMode, Enabled: r.mode == "android-auto" || r.mode == "manual", Mode: r.mode, Android: r.android, LastFailureReason: r.lastError, CacheSize: len(r.cache)}
	if !r.lastOK.IsZero() {
		v := r.lastOK
		result.LastSuccessfulLookup = &v
	}
	return result
}

func (r *Resolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	result, err := r.resolver.LookupIPAddr(ctx, host)
	if r.mode == "system" {
		r.record(err)
	}
	return result, err
}

func (r *Resolver) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{Resolver: r.resolver, Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	conn, err := d.DialContext(ctx, network, addr)
	var dnsErr *net.DNSError
	if r.mode == "system" {
		host, _, _ := net.SplitHostPort(addr)
		if _, parseErr := netip.ParseAddr(host); host != "" && parseErr != nil {
			if errors.As(err, &dnsErr) {
				r.record(dnsErr)
			} else if err == nil {
				r.record(nil)
			}
		}
	}
	return conn, err
}

// DialDNS implements the private DNS transport for net.Resolver.Dial. Go's
// resolver sees DNS-over-stream framing, while exchange chooses netd, UDP or TCP.
// The address supplied by Go is deliberately ignored: missing resolv.conf must
// never cause the process to send a query to its implicit loopback address.
func (r *Resolver) DialDNS(ctx context.Context, _, _ string) (net.Conn, error) {
	if r.mode == "invalid" {
		return nil, errUnavailable
	}
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		ctx, cancel := context.WithTimeout(ctx, r.timeout)
		defer cancel()
		deadline, _ := ctx.Deadline()
		_ = server.SetDeadline(deadline)
		stop := context.AfterFunc(ctx, func() { _ = server.Close() })
		defer stop()
		query, err := readFrame(server)
		if err != nil {
			return
		}
		packet, err := r.exchange(ctx, query)
		if err != nil {
			r.record(err)
			// Return SERVFAIL rather than an ambiguous EOF. The health state retains
			// the underlying coarse cause, and Go still handles its own retry policy.
			var q dnsmessage.Message
			if q.Unpack(query) != nil {
				return
			}
			q.Header.Response = true
			q.Header.RCode = dnsmessage.RCodeServerFailure
			q.Additionals = nil
			packet, err = q.Pack()
			if err != nil {
				return
			}
		}
		_ = writeFrame(server, packet)
	}()
	return client, nil
}

var errUnavailable = errors.New("resolver_unavailable")
var errDenied = errors.New("resolver_policy_denied")
var errResponse = errors.New("resolver_invalid_response")
var errServer = errors.New("resolver_server_error")
var errNoAnswer = errors.New("no_answer")

func (r *Resolver) record(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case err == nil:
		r.lastOK = time.Now().UTC()
	case errors.Is(err, errNoAnswer):
		r.lastError = "no_answer"
	case errors.Is(err, errDenied):
		r.lastError = "policy_denied"
	case errors.Is(err, context.DeadlineExceeded):
		r.lastError = "timeout"
	case errors.Is(err, errResponse):
		r.lastError = "invalid_response"
	case errors.Is(err, errServer):
		r.lastError = "server_error"
	default:
		var e net.Error
		var d *net.DNSError
		if errors.As(err, &e) && e.Timeout() {
			r.lastError = "timeout"
		} else if errors.As(err, &d) && d.IsNotFound {
			r.lastError = "no_answer"
		} else {
			r.lastError = "unavailable"
		}
	}
}

func (r *Resolver) prune(now time.Time) {
	for k, v := range r.cache {
		if !now.Before(v.expires) {
			delete(r.cache, k)
		}
	}
}

func (r *Resolver) currentGeneration(ctx context.Context) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if now.Sub(r.checked) < time.Second {
		return r.generation
	}
	r.checked = now
	var id string
	if r.android && r.mode != "manual" {
		id = r.networkID(ctx)
	}
	var parts []string
	if interfaces, err := net.Interfaces(); err == nil {
		for _, i := range interfaces {
			if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
				continue
			}
			parts = append(parts, strconv.Itoa(i.Index))
			if addresses, err := i.Addrs(); err == nil {
				for _, a := range addresses {
					parts = append(parts, a.String())
				}
			}
		}
	}
	slices.Sort(parts)
	stamp := id + "|" + strings.Join(parts, ",")
	if stamp != r.stamp {
		r.stamp = stamp
		r.generation++
		clear(r.cache)
	}
	return r.generation
}

func (r *Resolver) exchange(ctx context.Context, packet []byte) ([]byte, error) {
	var q dnsmessage.Message
	if q.Unpack(packet) != nil || q.Response || len(q.Questions) != 1 {
		return nil, errResponse
	}
	question := q.Questions[0]
	key := question
	key.Name = dnsmessage.MustNewName(strings.ToLower(key.Name.String()))
	requestedAt := time.Now()
	generation := r.currentGeneration(ctx)
	r.mu.Lock()
	entry, hit := r.cache[key]
	if generation == r.generation && hit && time.Now().Before(entry.expires) {
		p := slices.Clone(entry.packet)
		r.mu.Unlock()
		p[0] = packet[0]
		p[1] = packet[1]
		return p, nil
	}
	r.mu.Unlock()
	response, parsed, err := r.resolveChain(ctx, packet, q)
	if err != nil {
		return nil, err
	}
	if generation != r.currentGeneration(ctx) {
		return nil, errUnavailable
	}
	ttl, negative := answerTTL(parsed)
	expires := requestedAt.Add(min(time.Duration(ttl)*time.Second, r.ttlCap))
	if ttl > 0 && time.Now().Before(expires) {
		r.mu.Lock()
		now := time.Now()
		r.prune(now)
		if generation == r.generation {
			if len(r.cache) >= cacheLimit {
				for k := range r.cache {
					delete(r.cache, k)
					break
				}
			}
			r.cache[key] = cached{slices.Clone(response), expires}
		}
		r.mu.Unlock()
	}
	if negative {
		r.record(errNoAnswer)
	} else {
		r.record(nil)
	}
	return response, nil
}

func answerTTL(m dnsmessage.Message) (uint32, bool) {
	ttl := ^uint32(0)
	positive := false
	for _, a := range m.Answers {
		if a.Header.Class != dnsmessage.ClassINET {
			continue
		}
		switch a.Header.Type {
		case dnsmessage.TypeCNAME:
			ttl = min(ttl, a.Header.TTL)
		case m.Questions[0].Type:
			ttl = min(ttl, a.Header.TTL)
			positive = true
		}
	}
	if positive && m.RCode == dnsmessage.RCodeSuccess {
		return ttl, false
	}
	for _, a := range m.Authorities {
		if soa, ok := a.Body.(*dnsmessage.SOAResource); ok && a.Header.Class == dnsmessage.ClassINET {
			ttl = min(ttl, a.Header.TTL, soa.MinTTL)
			return min(ttl, 30), true
		}
	}
	return 0, true
}

// resolveChain handles nameservers that return a partial CNAME chain, and
// ignores terminal records whose owner is not the final target of that chain.
func (r *Resolver) resolveChain(ctx context.Context, raw []byte, root dnsmessage.Message) ([]byte, dnsmessage.Message, error) {
	query := root
	owner := root.Questions[0].Name
	qt := root.Questions[0].Type
	equal := func(a, b dnsmessage.Name) bool { return strings.EqualFold(a.String(), b.String()) }
	if qt != dnsmessage.TypeA && qt != dnsmessage.TypeAAAA {
		return r.resolve(ctx, raw, root)
	}
	visited := map[string]bool{strings.ToLower(owner.String()): true}
	var chain []dnsmessage.Resource
	for {
		_, m, err := r.resolve(ctx, raw, query)
		if err != nil {
			return nil, m, err
		}
		for {
			var answers []dnsmessage.Resource
			var alias *dnsmessage.Resource
			for i := range m.Answers {
				rr := &m.Answers[i]
				if rr.Header.Class != dnsmessage.ClassINET || !equal(rr.Header.Name, owner) {
					continue
				}
				if rr.Header.Type == qt {
					answers = append(answers, *rr)
				}
				if rr.Header.Type == dnsmessage.TypeCNAME {
					if alias != nil && !equal(alias.Body.(*dnsmessage.CNAMEResource).CNAME, rr.Body.(*dnsmessage.CNAMEResource).CNAME) {
						return nil, m, errResponse
					}
					alias = rr
				}
			}
			if len(answers) > 0 || alias == nil {
				if len(answers) == 0 && len(chain) > 0 && m.RCode == dnsmessage.RCodeSuccess && len(m.Authorities) == 0 && !equal(query.Questions[0].Name, owner) {
					// Only a partial chain came back; query the missing canonical name.
					query.Questions = []dnsmessage.Question{{Name: owner, Type: qt, Class: dnsmessage.ClassINET}}
					raw, err = query.Pack()
					if err != nil {
						return nil, m, errResponse
					}
					break
				}
				if alias != nil {
					return nil, m, errResponse
				}
				m.Questions = root.Questions
				m.Answers = append(chain, answers...)
				m.Additionals = nil // no unrelated glue enters the in-process cache
				if !equal(root.Questions[0].Name, query.Questions[0].Name) {
					m.AuthenticData = false
				}
				b, err := m.Pack()
				return b, m, err
			}
			chain = append(chain, *alias)
			owner = alias.Body.(*dnsmessage.CNAMEResource).CNAME
			key := strings.ToLower(owner.String())
			if visited[key] || len(chain) > 8 {
				return nil, m, errResponse
			}
			visited[key] = true
		}
	}
}

func checkedPacket(raw []byte, q dnsmessage.Message) (dnsmessage.Message, error) {
	var m dnsmessage.Message
	if err := m.Unpack(raw); err != nil || !m.Response || m.ID != q.ID || m.OpCode != q.OpCode || len(m.Questions) != 1 || m.Questions[0].Type != q.Questions[0].Type || m.Questions[0].Class != q.Questions[0].Class || !strings.EqualFold(m.Questions[0].Name.String(), q.Questions[0].Name.String()) {
		return m, errResponse
	}
	if m.RCode != dnsmessage.RCodeSuccess && m.RCode != dnsmessage.RCodeNameError {
		return m, errServer
	}
	return m, nil
}

func (r *Resolver) resolve(ctx context.Context, raw []byte, q dnsmessage.Message) ([]byte, dnsmessage.Message, error) {
	last := errUnavailable
	if r.mode == "android-auto" || r.mode == "android-system" {
		budget := r.timeout
		if r.mode == "android-auto" {
			budget = min(r.timeout/2, 900*time.Millisecond)
		}
		sub, cancel := context.WithTimeout(ctx, budget)
		b, err := r.androidExchange(sub, raw)
		cancel()
		if err == nil {
			m, parseErr := checkedPacket(b, q)
			if parseErr == nil && !m.Truncated {
				return b, m, nil
			}
			err = errResponse
			// A reachable netd is authoritative for its network, including policy or
			// Private DNS failures; don't leak these queries to public fallback.
			if parseErr != nil {
				return nil, m, parseErr
			}
		}
		if r.mode == "android-system" || (errors.Is(err, errDenied) || errors.Is(err, errServer)) {
			return nil, dnsmessage.Message{}, err
		}
		last = err
	}
	// Avoid leaking private search domains to public resolvers on Android auto.
	if r.mode == "android-auto" && !strings.Contains(strings.TrimSuffix(q.Questions[0].Name.String(), "."), ".") {
		return nil, dnsmessage.Message{}, last
	}
	for pass := 0; pass < 2; pass++ {
		for i, addr := range r.addresses {
			for j, network := range []string{"udp", "tcp"} {
				deadline, _ := ctx.Deadline()
				remaining := time.Until(deadline)
				if remaining <= 0 {
					return nil, dnsmessage.Message{}, context.DeadlineExceeded
				}
				slots := 2*(len(r.addresses)-i) - j
				budget := min(900*time.Millisecond, remaining/time.Duration(slots))
				sub, cancel := context.WithTimeout(ctx, budget)
				b, err := r.wire(sub, endpoint{network, addr}, raw)
				cancel()
				if err != nil {
					last = err
					continue
				}
				m, err := checkedPacket(b, q)
				if err == nil && !m.Truncated {
					return b, m, nil
				}
				if err == nil {
					err = errResponse
				}
				last = err
			}
		}
		if pass == 0 && len(r.addresses) > 0 {
			select {
			case <-ctx.Done():
				return nil, dnsmessage.Message{}, ctx.Err()
			case <-time.After(60 * time.Millisecond):
			}
		}
	}
	return nil, dnsmessage.Message{}, last
}

func (r *Resolver) wire(ctx context.Context, e endpoint, packet []byte) ([]byte, error) {
	conn, err := r.dial(ctx, e.network, e.address)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err = conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if e.network == "tcp" {
		if err = writeFrame(conn, packet); err != nil {
			return nil, err
		}
		return readFrame(conn)
	}
	if _, err = conn.Write(packet); err != nil {
		return nil, err
	}
	data := make([]byte, 4096)
	n, err := conn.Read(data)
	return data[:n], err
}

func frameSize(r io.Reader) (int, error) {
	var h [2]byte
	_, err := io.ReadFull(r, h[:])
	return int(h[0])<<8 | int(h[1]), err
}
func readFrame(r io.Reader) ([]byte, error) {
	n, err := frameSize(r)
	if err != nil {
		return nil, err
	}
	if n < 12 {
		return nil, errResponse
	}
	b := make([]byte, n)
	_, err = io.ReadFull(r, b)
	return b, err
}
func writeFrame(w io.Writer, b []byte) error {
	if len(b) > 65535 {
		return fmt.Errorf("DNS packet too large")
	}
	frame := append([]byte{byte(len(b) >> 8), byte(len(b))}, b...)
	_, err := w.Write(frame)
	return err
}
