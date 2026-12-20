package calls

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/turn/v5"
)

const relayRealm = "novabase-calls"

type turnCounters struct{ accepted, rejected, limited, bytes atomic.Uint64 }

// The embedded relay is intentionally not a general-purpose TURN service. Only
// this instance's media UDP endpoint can be reached, even with valid credentials.
// Relay sockets bind to loopback and do not consume a public port range.
func (s *Server) startRelay() (err error) {
	if s.cfg.TURNPort == 0 && s.cfg.TLSCertFile == "" {
		return nil
	}
	var listeners []net.Listener
	var datagrams []net.PacketConn
	defer func() {
		if err != nil {
			for _, l := range listeners {
				_ = l.Close()
			}
			for _, p := range datagrams {
				_ = p.Close()
			}
		}
	}()
	type path struct {
		bind, advertised      string
		localPort, publicPort int
		aliases               *turnAliases
		edge                  *edgeConnector
		turnHost, turnTLSHost string
	}
	plainHost := s.cfg.AdvertiseIP
	if s.cfg.LocalDevelopment && s.edge == nil {
		plainHost = s.cfg.TURNHost
	}
	paths := []path{{s.cfg.BindIP, s.cfg.AdvertiseIP, s.localMediaPort, s.mediaPort, s.aliases, s.edge, plainHost, s.cfg.TURNHost}}
	if v := s.ipv6; v != nil {
		paths = append(paths, path{v.bind, v.advertised, v.port, v.port, v.aliases, nil, v.advertised, s.cfg.TURNHostIPv6})
	}

	cfg := turn.ServerConfig{
		Realm:              relayRealm,
		AllocationLifetime: 2 * time.Minute,
		AuthHandler: func(a *turn.RequestAttributes) (string, []byte, bool) {
			s.mu.Lock()
			p, cred := s.turnAuthLocked(a.Username, time.Now())
			s.mu.Unlock()
			if p == nil || a.Realm != relayRealm {
				return "", nil, false
			}
			return a.Username, turn.GenerateAuthKey(a.Username, relayRealm, cred.password), true
		},
		QuotaHandler: func(user, realm string, addr net.Addr) bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			p, _ := s.turnAuthLocked(user, time.Now())
			ok := p != nil && p.allocationLimiter.Allow()
			if !ok {
				s.turnStats.limited.Add(1)
			}
			return ok
		},
		EventHandler: turn.EventHandler{
			OnAuth: func(_, _ net.Addr, _, _, _, _ string, verdict bool) {
				if verdict {
					s.turnStats.accepted.Add(1)
				} else {
					s.turnStats.rejected.Add(1)
				}
			},
		},
	}
	var pair *tls.Certificate
	if s.cfg.TLSCertFile != "" {
		loaded, err := tls.LoadX509KeyPair(s.cfg.TLSCertFile, s.cfg.TLSKeyFile)
		if err != nil {
			return fmt.Errorf("load Calls TURN TLS keys: %w", err)
		}
		pair = &loaded
	}
	for _, route := range paths {
		advertised := &net.UDPAddr{IP: net.ParseIP(route.advertised), Port: route.publicPort}
		local := &net.UDPAddr{IP: net.ParseIP(route.bind), Port: route.localPort}
		permittedIP := func(_ net.Addr, peer net.IP) bool { return peer.Equal(advertised.IP) }
		udpNetwork, tcpNetwork := "udp4", "tcp4"
		loopback := net.IPv4(127, 0, 0, 1)
		if advertised.IP.To4() == nil {
			udpNetwork, tcpNetwork = "udp6", "tcp6"
			loopback = net.IPv6loopback
		}
		newGenerator := func() *limitedRelayGenerator {
			return &limitedRelayGenerator{
				rangeGenerator: &turn.RelayAddressGeneratorPortRange{
					RelayAddress: loopback, Address: loopback.String(), MinPort: uint16(s.cfg.RelayMin), MaxPort: uint16(s.cfg.RelayMax), MaxRetries: 28, Net: newMediaNetwork(loopback),
				},
				advertised: advertised, local: local, network: udpNetwork, aliases: route.aliases,
				reserve: func(user string) (time.Time, func(int) bool, func(), string, bool) {
					s.mu.Lock()
					defer s.mu.Unlock()
					p, key := s.turnAuthLocked(user, time.Now())
					if p == nil || p.allocations >= 40 {
						s.turnStats.limited.Add(1)
						return time.Time{}, nil, nil, "", false
					}
					p.allocations++
					allow := func(n int) bool {
						s.mu.Lock()
						defer s.mu.Unlock()
						now := time.Now()
						current, _ := s.turnAuthLocked(user, now)
						if current != p || !p.bandwidth.AllowN(now, n) {
							s.turnStats.limited.Add(1)
							return false
						}
						s.turnStats.bytes.Add(uint64(n))
						return true
					}
					release := func() { s.mu.Lock(); defer s.mu.Unlock(); p.allocations-- }
					return key.until, allow, release, p.id, true
				},
			}
		}
		if s.cfg.TURNPort != 0 {
			port := strconv.Itoa(s.cfg.TURNPort)
			bindPort := port
			if route.edge != nil {
				bindPort = "0"
			}
			addr := net.JoinHostPort(route.bind, bindPort)
			rawUDP, err := net.ListenPacket(udpNetwork, addr)
			if err != nil {
				return fmt.Errorf("listen for Calls TURN UDP: %w", err)
			}
			var udp net.PacketConn = rawUDP
			if route.edge != nil {
				route.edge.turn = newEdgePacketConn(edgeTURN, rawUDP, route.edge.send)
				udp = route.edge.turn
			}
			datagrams = append(datagrams, udp)
			cfg.PacketConnConfigs = append(cfg.PacketConnConfigs, turn.PacketConnConfig{PacketConn: udp, RelayAddressGenerator: newGenerator(), PermissionHandler: permittedIP})
			tcp, err := net.Listen(tcpNetwork, addr)
			if err != nil {
				return fmt.Errorf("listen for Calls TURN TCP: %w", err)
			}
			if route.edge != nil {
				route.edge.turnLocal = tcp.Addr().String()
			}
			listeners = append(listeners, tcp)
			cfg.ListenerConfigs = append(cfg.ListenerConfigs, turn.ListenerConfig{Listener: limitTURNListener(tcp), RelayAddressGenerator: newGenerator(), PermissionHandler: permittedIP})
			domain := net.JoinHostPort(route.turnHost, port)
			s.turnURLs = append(s.turnURLs, "turn:"+domain+"?transport=udp", "turn:"+domain+"?transport=tcp")
		}
		now := time.Now()
		if pair != nil && pair.Leaf != nil && !now.Before(pair.Leaf.NotBefore) && now.Before(pair.Leaf.NotAfter) && pair.Leaf.VerifyHostname(route.turnTLSHost) == nil && turnHostRoutesTo(route.turnTLSHost, route.advertised) {
			port := strconv.Itoa(s.cfg.TURNtlsPort)
			bindPort := port
			if route.edge != nil {
				bindPort = "0"
			}
			listener, err := net.Listen(tcpNetwork, net.JoinHostPort(route.bind, bindPort))
			if err != nil {
				return fmt.Errorf("listen for Calls TURN TLS: %w", err)
			}
			if route.edge != nil {
				route.edge.turnsLocal = listener.Addr().String()
			}
			listeners = append(listeners, listener)
			cfg.ListenerConfigs = append(cfg.ListenerConfigs, turn.ListenerConfig{Listener: tls.NewListener(limitTURNListener(listener), &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{*pair}}), RelayAddressGenerator: newGenerator(), PermissionHandler: permittedIP})
			url := "turns:" + net.JoinHostPort(route.turnTLSHost, port) + "?transport=tcp"
			if !slices.Contains(s.turnURLs, url) {
				s.turnURLs = append(s.turnURLs, url)
			}
		} else if pair != nil {
			s.turnTLSWarnings = append(s.turnTLSWarnings, "TURN TLS disabled: current certificate or DNS does not match the configured route for "+udpNetwork)
		}
	}
	if len(cfg.PacketConnConfigs) == 0 && len(cfg.ListenerConfigs) == 0 {
		return nil
	}
	s.turn, err = turn.NewServer(cfg)
	return err
}

func turnHostRoutesTo(host, advertised string) bool {
	want, e := netip.ParseAddr(advertised)
	if e != nil {
		return false
	}
	if got, e := netip.ParseAddr(host); e == nil {
		return got == want
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	kind := "ip4"
	if want.Is6() {
		kind = "ip6"
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, kind, host)
	if err != nil || len(addrs) == 0 {
		return false
	}
	for _, ip := range addrs {
		if ip.Unmap() != want {
			return false
		}
	}
	return true
}

type limitedRelayGenerator struct {
	rangeGenerator    *turn.RelayAddressGeneratorPortRange
	network           string
	aliases           *turnAliases
	reserve           func(string) (time.Time, func(int) bool, func(), string, bool)
	advertised, local *net.UDPAddr
}

func (g *limitedRelayGenerator) Validate() error { return g.rangeGenerator.Validate() }

func (g *limitedRelayGenerator) AllocatePacketConn(c turn.AllocateListenerConfig) (net.PacketConn, net.Addr, error) {
	if c.RequestedPort != 0 && (c.RequestedPort < int(g.rangeGenerator.MinPort) || c.RequestedPort > int(g.rangeGenerator.MaxPort)) {
		return nil, nil, fmt.Errorf("TURN relay port outside range")
	}
	until, allow, release, sessionID, ok := g.reserve(c.UserID)
	if !ok {
		return nil, nil, fmt.Errorf("Calls TURN credentials are not active")
	}
	c.Network = g.network
	p, a, err := g.rangeGenerator.AllocatePacketConn(c)
	if err != nil {
		release()
		return nil, nil, err
	}
	u, ok := a.(*net.UDPAddr)
	if !ok {
		_ = p.Close()
		release()
		return nil, nil, fmt.Errorf("invalid Calls TURN relay address")
	}
	removeAlias := g.aliases.put(u.Port, sessionID)
	finish := func() { removeAlias(); release() }
	wrapped := &relayConn{PacketConn: p, advertised: g.advertised, local: g.local, allow: allow, release: finish}
	wrapped.timer = time.AfterFunc(max(time.Millisecond, time.Until(until)), func() { wrapped.once.Do(finish); _ = p.Close() })
	return wrapped, &net.UDPAddr{IP: g.advertised.IP, Port: u.Port}, nil
}

func (*limitedRelayGenerator) AllocateListener(turn.AllocateListenerConfig) (net.Listener, net.Addr, error) {
	return nil, nil, fmt.Errorf("TURN only supports UDP media allocations")
}

func (*limitedRelayGenerator) AllocateConn(turn.AllocateConnConfig) (net.Conn, error) {
	return nil, fmt.Errorf("TURN only supports UDP media allocations")
}

type relayConn struct {
	net.PacketConn
	allow             func(int) bool
	timer             *time.Timer
	release           func()
	once              sync.Once
	advertised, local *net.UDPAddr
}

func sameUDP(a net.Addr, b *net.UDPAddr) bool {
	u, ok := a.(*net.UDPAddr)
	return ok && u.Port == b.Port && u.IP.Equal(b.IP)
}

func (r *relayConn) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, a, err := r.PacketConn.ReadFrom(p)
		if err != nil {
			return n, a, err
		}
		if sameUDP(a, r.local) && (r.allow == nil || r.allow(n)) {
			return n, r.advertised, nil
		}
	}
}

func (r *relayConn) WriteTo(p []byte, a net.Addr) (int, error) {
	if !sameUDP(a, r.advertised) {
		return 0, fmt.Errorf("TURN peer is not the NovaBase media endpoint")
	}
	if r.allow != nil && !r.allow(len(p)) {
		return 0, fmt.Errorf("Calls TURN packet not permitted")
	}
	return r.PacketConn.WriteTo(p, r.local)
}

func (r *relayConn) Close() error {
	if r.timer != nil {
		r.timer.Stop()
	}
	if r.release != nil {
		r.once.Do(r.release)
	}
	return r.PacketConn.Close()
}

type turnListener struct {
	net.Listener
	mu      sync.Mutex
	closed  bool
	clients map[*turnConn]struct{}
}

func limitTURNListener(l net.Listener) *turnListener {
	return &turnListener{Listener: l, clients: make(map[*turnConn]struct{})}
}

func (l *turnListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			_ = c.Close()
			return nil, net.ErrClosed
		}
		if len(l.clients) >= 256 {
			l.mu.Unlock()
			_ = c.Close()
			continue
		}
		t := &turnConn{Conn: c, parent: l}
		l.clients[t] = struct{}{}
		l.mu.Unlock()
		return t, nil
	}
}

func (l *turnListener) Close() error {
	l.mu.Lock()
	l.closed = true
	clients := l.clients
	l.clients = make(map[*turnConn]struct{})
	l.mu.Unlock()
	for c := range clients {
		_ = c.Close()
	}
	return l.Listener.Close()
}

type turnConn struct {
	net.Conn
	parent *turnListener
}

func (c *turnConn) Read(p []byte) (int, error) {
	_ = c.SetReadDeadline(time.Now().Add(90 * time.Second))
	return c.Conn.Read(p)
}

func (c *turnConn) Write(p []byte) (int, error) {
	_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return c.Conn.Write(p)
}

func (c *turnConn) Close() error {
	c.parent.mu.Lock()
	delete(c.parent.clients, c)
	c.parent.mu.Unlock()
	return c.Conn.Close()
}
