package calls

import (
	"crypto/tls"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/pion/turn/v5"
)

const relayRealm = "novabase-calls"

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
	advertised := &net.UDPAddr{IP: net.ParseIP(s.cfg.AdvertiseIP).To4(), Port: s.mediaPort}
	local := &net.UDPAddr{IP: net.ParseIP(s.cfg.BindIP).To4(), Port: s.mediaPort}
	cfg := turn.ServerConfig{
		Realm:              relayRealm,
		AllocationLifetime: 2 * time.Minute,
		AuthHandler: func(a *turn.RequestAttributes) (string, []byte, bool) {
			s.mu.Lock()
			p := s.sessions[a.Username]
			if p == nil || time.Now().After(p.expires) || a.Realm != relayRealm || p.turnPassword == "" {
				s.mu.Unlock()
				return "", nil, false
			}
			password := p.turnPassword
			s.mu.Unlock()
			return a.Username, turn.GenerateAuthKey(a.Username, relayRealm, password), true
		},
		QuotaHandler: func(user, realm string, addr net.Addr) bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			p := s.sessions[user]
			return p != nil && time.Now().Before(p.expires) && p.allocations < 40 && p.allocationLimiter.Allow()
		},
		EventHandler: turn.EventHandler{
			OnAllocationCreated: func(_, _ net.Addr, _, user, _ string, _ net.Addr, _ int) {
				s.mu.Lock()
				if p := s.sessions[user]; p != nil {
					p.allocations++
				}
				s.mu.Unlock()
			},
			OnAllocationDeleted: func(_, _ net.Addr, _, user, _ string) {
				s.mu.Lock()
				if p := s.sessions[user]; p != nil && p.allocations > 0 {
					p.allocations--
				}
				s.mu.Unlock()
			},
		},
	}
	permittedIP := func(_ net.Addr, peer net.IP) bool {
		return peer.Equal(advertised.IP)
	}
	newGenerator := func() *limitedRelayGenerator {
		return &limitedRelayGenerator{
			rangeGenerator: &turn.RelayAddressGeneratorPortRange{
				RelayAddress: net.IPv4(127, 0, 0, 1), Address: "127.0.0.1",
				MinPort: uint16(s.cfg.RelayMin), MaxPort: uint16(s.cfg.RelayMax), MaxRetries: 28, Net: newMediaNetwork(net.IPv4(127, 0, 0, 1)),
			},
			advertised: advertised, local: local,
		}
	}
	if s.cfg.TURNPort != 0 {
		port := strconv.Itoa(s.cfg.TURNPort)
		addr := net.JoinHostPort(s.cfg.BindIP, port)
		udp, err := net.ListenPacket("udp4", addr)
		if err != nil {
			return fmt.Errorf("listen for calls TURN UDP: %w", err)
		}
		datagrams = append(datagrams, udp)
		cfg.PacketConnConfigs = append(cfg.PacketConnConfigs, turn.PacketConnConfig{
			PacketConn: udp, RelayAddressGenerator: newGenerator(), PermissionHandler: permittedIP,
		})
		tcp, err := net.Listen("tcp4", addr)
		if err != nil {
			return fmt.Errorf("listen for calls TURN TCP: %w", err)
		}
		listeners = append(listeners, tcp)
		cfg.ListenerConfigs = append(cfg.ListenerConfigs, turn.ListenerConfig{
			Listener: limitTURNListener(tcp), RelayAddressGenerator: newGenerator(), PermissionHandler: permittedIP,
		})
		domain := net.JoinHostPort(s.cfg.TURNHost, port)
		s.turnURLs = append(s.turnURLs, "turn:"+domain+"?transport=udp", "turn:"+domain+"?transport=tcp")
	}
	if s.cfg.TLSCertFile != "" {
		pair, err := tls.LoadX509KeyPair(s.cfg.TLSCertFile, s.cfg.TLSKeyFile)
		if err != nil {
			return fmt.Errorf("load calls TURN TLS keys: %w", err)
		}
		port := strconv.Itoa(s.cfg.TURNtlsPort)
		listener, err := net.Listen("tcp4", net.JoinHostPort(s.cfg.BindIP, port))
		if err != nil {
			return fmt.Errorf("listen for calls TURN TLS: %w", err)
		}
		listeners = append(listeners, listener)
		cfg.ListenerConfigs = append(cfg.ListenerConfigs, turn.ListenerConfig{
			Listener: tls.NewListener(limitTURNListener(listener), &tls.Config{
				MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair},
			}),
			RelayAddressGenerator: newGenerator(), PermissionHandler: permittedIP,
		})
		s.turnURLs = append(s.turnURLs, "turns:"+net.JoinHostPort(s.cfg.TURNHost, port)+"?transport=tcp")
	}
	s.turn, err = turn.NewServer(cfg)
	return err
}

type limitedRelayGenerator struct {
	rangeGenerator    *turn.RelayAddressGeneratorPortRange
	advertised, local *net.UDPAddr
}

func (g *limitedRelayGenerator) Validate() error { return g.rangeGenerator.Validate() }

func (g *limitedRelayGenerator) AllocatePacketConn(c turn.AllocateListenerConfig) (net.PacketConn, net.Addr, error) {
	if c.RequestedPort != 0 && (c.RequestedPort < int(g.rangeGenerator.MinPort) || c.RequestedPort > int(g.rangeGenerator.MaxPort)) {
		return nil, nil, fmt.Errorf("TURN relay port outside range")
	}
	c.Network = "udp4"
	p, a, err := g.rangeGenerator.AllocatePacketConn(c)
	if err != nil {
		return nil, nil, err
	}
	return &relayConn{PacketConn: p, advertised: g.advertised, local: g.local}, a, nil
}

func (*limitedRelayGenerator) AllocateListener(turn.AllocateListenerConfig) (net.Listener, net.Addr, error) {
	return nil, nil, fmt.Errorf("TURN only supports UDP media allocations")
}

func (*limitedRelayGenerator) AllocateConn(turn.AllocateConnConfig) (net.Conn, error) {
	return nil, fmt.Errorf("TURN only supports UDP media allocations")
}

type relayConn struct {
	net.PacketConn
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
		if sameUDP(a, r.local) {
			return n, r.advertised, nil
		}
	}
}

func (r *relayConn) WriteTo(p []byte, a net.Addr) (int, error) {
	if !sameUDP(a, r.advertised) {
		return 0, fmt.Errorf("TURN peer is not the NovaBase media endpoint")
	}
	return r.PacketConn.WriteTo(p, r.local)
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
