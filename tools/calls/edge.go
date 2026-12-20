package calls

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	quic "github.com/quic-go/quic-go"
	"golang.org/x/time/rate"
)

const edgeALPN = "novabase-calls-edge/1"
const heartbeatEvery = 10 * time.Second

// EdgeConfig names a provisioned relay. Roots must authorize relay-role
// identities, not deployment job operators or arbitrary public web certificates.
// The deployment must supply the role-issued files separately from NovaBase.
type EdgeConfig struct {
	Address, Name             string
	CAFile, CertFile, KeyFile string
}

// EdgeNodeConfig configures the standalone relay binary mode. It requires no
// database, tenant API credentials, SRTP key material, or NovaBase HTTP state.
type EdgeNodeConfig struct {
	BindIP, AdvertiseIP, ControlName, Region      string
	ControlPort, MediaPort, TURNPort, TURNtlsPort int
	CAFile, CertFile, KeyFile                     string
	localDevelopment                              bool
}

type edgeAnnouncement struct {
	Address     string `json:"address"`
	Region      string `json:"region"`
	MediaPort   int    `json:"mediaPort"`
	TURNPort    int    `json:"turnPort"`
	TURNtlsPort int    `json:"turnsPort"`
	Capacity    int    `json:"capacity"`
	Active      int    `json:"active"`
}

func edgeTLS(caFile, certFile, keyFile string) (*tls.Config, error) {
	if caFile == "" || certFile == "" || keyFile == "" {
		return nil, errors.New("relay-role CA, certificate and key are required")
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("no Calls relay-role CA certificates found")
	}
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	if _, ok := pair.PrivateKey.(ed25519.PrivateKey); !ok {
		return nil, errors.New("Calls requires an Ed25519 relay-role identity certificate")
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{edgeALPN}, RootCAs: roots, ClientCAs: roots, Certificates: []tls.Certificate{pair}}, nil
}

func roleIdentity(cert *x509.Certificate, name string, usage x509.ExtKeyUsage) error {
	now := time.Now()
	if cert == nil || cert.IsCA || !now.Before(cert.NotAfter) || now.Before(cert.NotBefore) || !slices.Contains(cert.ExtKeyUsage, usage) {
		return errors.New("invalid or expired Calls role certificate")
	}
	if _, ok := cert.PublicKey.(ed25519.PublicKey); !ok {
		return errors.New("Calls role identity must be Ed25519")
	}
	for _, dns := range cert.DNSNames {
		if strings.EqualFold(name, dns) && !strings.Contains(dns, "*") {
			return nil
		}
	}
	return errors.New("Calls role certificate does not carry the exact admitted identity")
}

func edgeQUIC() *quic.Config {
	return &quic.Config{EnableDatagrams: true, MaxIdleTimeout: 25 * time.Second, KeepAlivePeriod: 8 * time.Second,
		HandshakeIdleTimeout: 5 * time.Second, MaxIncomingStreams: 128, MaxIncomingUniStreams: -1,
		InitialStreamReceiveWindow: 32 << 10, MaxStreamReceiveWindow: 128 << 10,
		InitialConnectionReceiveWindow: 256 << 10, MaxConnectionReceiveWindow: 2 << 20}
}

// A signed response is bound to a freshly generated per-heartbeat nonce and the
// mutually authenticated connection. Dropping an edge closes its routes; old
// announcements cannot keep it selected or nominate a different destination.
func signedAnnouncement(ctx context.Context, q *quic.Conn, want edgeAnnouncement) (edgeAnnouncement, error) {
	var zero edgeAnnouncement
	certs := q.ConnectionState().TLS.PeerCertificates
	if len(certs) == 0 || !time.Now().Before(certs[0].NotAfter) {
		return zero, errors.New("missing Calls relay identity")
	}
	verified, ok := certs[0].PublicKey.(ed25519.PublicKey)
	if !ok {
		return zero, errors.New("invalid Calls relay signing identity")
	}
	s, err := q.OpenStreamSync(ctx)
	if err != nil {
		return zero, err
	}
	defer s.CancelRead(0)
	defer s.Close()
	_ = s.SetDeadline(time.Now().Add(3 * time.Second))
	request := make([]byte, 33)
	request[0] = 0x01
	rand.Read(request[1:])
	if _, err := s.Write(request); err != nil {
		return zero, err
	}
	var size [2]byte
	if _, err := io.ReadFull(s, size[:]); err != nil {
		return zero, err
	}
	n := binary.BigEndian.Uint16(size[:])
	if n < 2 || n > 1024 {
		return zero, errors.New("invalid Calls relay heartbeat length")
	}
	b := make([]byte, int(n)+ed25519.SignatureSize)
	if _, err := io.ReadFull(s, b); err != nil {
		return zero, err
	}
	if !ed25519.Verify(verified, append([]byte(edgeALPN), append(request, b[:n]...)...), b[n:]) {
		return zero, errors.New("invalid Calls relay heartbeat signature")
	}
	var a edgeAnnouncement
	if json.Unmarshal(b[:n], &a) != nil || a.Address != want.Address || a.MediaPort != want.MediaPort || a.TURNPort != want.TURNPort || a.TURNtlsPort != want.TURNtlsPort || a.Capacity <= 0 || a.Active < 0 || a.Active > a.Capacity || len(a.Region) > 64 {
		return zero, errors.New("Calls relay heartbeat differs from the provisioned route")
	}
	return a, nil
}

func respondAnnouncement(s *quic.Stream, signer ed25519.PrivateKey, announce func() edgeAnnouncement) {
	defer s.Close()
	defer s.CancelRead(0)
	_ = s.SetDeadline(time.Now().Add(3 * time.Second))
	var req [33]byte
	if _, err := io.ReadFull(s, req[:]); err != nil || req[0] != 0x01 {
		return
	}
	payload, err := json.Marshal(announce())
	if err != nil || len(payload) > 1024 {
		return
	}
	sig := ed25519.Sign(signer, append([]byte(edgeALPN), append(req[:], payload...)...))
	response := make([]byte, 2, 2+len(payload)+len(sig))
	binary.BigEndian.PutUint16(response, uint16(len(payload)))
	response = append(response, payload...)
	response = append(response, sig...)
	_, _ = s.Write(response)
}

type edgePeerKey struct {
	kind byte
	addr netip.AddrPort
}

type edgeProxy struct {
	mu         sync.Mutex
	wire       *edgeWire
	peers      map[edgePeerKey]time.Time
	limit      *rate.Limiter
	localPeers map[netip.Addr]bool
}

const edgePeerLimit = 2048

func (p *edgeProxy) assign(w *edgeWire) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.wire != nil {
		return false
	}
	p.wire = w
	p.peers = make(map[edgePeerKey]time.Time)
	return true
}

func (p *edgeProxy) remove(w *edgeWire) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.wire == w {
		p.wire = nil
		p.peers = nil
	}
}

func (p *edgeProxy) fromClient(kind byte, addr netip.AddrPort) *edgeWire {
	p.mu.Lock()
	defer p.mu.Unlock()
	ip := addr.Addr().Unmap()
	if p.wire == nil || !(publicIP(ip) || p.localPeers[ip]) {
		return nil
	}
	now := time.Now()
	key := edgePeerKey{kind, addr}
	if _, ok := p.peers[key]; !ok && len(p.peers) >= edgePeerLimit {
		for k, expiry := range p.peers {
			if !now.Before(expiry) {
				delete(p.peers, k)
			}
		}
		if len(p.peers) >= edgePeerLimit {
			return nil
		}
	}
	p.peers[key] = now.Add(45 * time.Second)
	return p.wire
}

func (p *edgeProxy) permits(w *edgeWire, key edgePeerKey) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.wire == w && time.Now().Before(p.peers[key])
}

func (p *edgeProxy) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, expiry := range p.peers {
		if time.Now().Before(expiry) {
			n++
		}
	}
	return n
}

func (p *edgeProxy) readUDP(ctx context.Context, kind byte, udp *net.UDPConn) {
	b := make([]byte, maxMediaBytes+1)
	for ctx.Err() == nil {
		n, from, err := udp.ReadFromUDPAddrPort(b)
		if err != nil {
			return
		}
		if n < 1 || n > maxMediaBytes || !p.limit.AllowN(time.Now(), n) {
			continue
		}
		from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		if w := p.fromClient(kind, from); w != nil {
			_ = w.send(edgeDatagram{kind, from, b[:n]})
		}
	}
}

// RunEdgeNode forwards only U(DP) and TCP packets for its configured Calls
// listeners. WebRTC keys, TURN credentials and TLS termination stay on the
// control node. No payload is logged or written to disk.
func RunEdgeNode(ctx context.Context, c EdgeNodeConfig) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	bind, ok := specificIP(c.BindIP)
	advertised, publicOK := specificIP(c.AdvertiseIP)
	if !ok || !publicOK || bind.Is4() != advertised.Is4() || !(publicIP(advertised) || c.localDevelopment && bind.IsLoopback() && advertised.IsLoopback()) {
		return errors.New("Calls relay requires a public advertised address in the bind address family")
	}
	if c.localDevelopment && (!bind.IsLoopback() || !advertised.IsLoopback()) {
		return errors.New("Calls local relay fixture requires both addresses on loopback")
	}
	if c.ControlName == "" || len(c.Region) > 64 {
		return errors.New("Calls relay requires an admitted control identity and bounded region")
	}
	seen := make(map[int]bool)
	for i, port := range []int{c.ControlPort, c.MediaPort, c.TURNPort, c.TURNtlsPort} {
		if i > 1 && port == 0 {
			continue
		}
		if port < 1 || port > 65535 || seen[port] {
			return errors.New("Calls relay listener ports must be distinct and valid")
		}
		seen[port] = true
	}
	tlsCfg, err := edgeTLS(c.CAFile, c.CertFile, c.KeyFile)
	if err != nil {
		return err
	}
	tlsCfg.ClientAuth = tls.RequireAndVerifyClientCert
	tlsCfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errors.New("missing Calls control identity")
		}
		return roleIdentity(cs.PeerCertificates[0], c.ControlName, x509.ExtKeyUsageClientAuth)
	}
	addr := func(port int) string { return net.JoinHostPort(bind.String(), strconv.Itoa(port)) }
	udpNet, tcpNet := "udp4", "tcp4"
	if bind.Is6() {
		udpNet, tcpNet = "udp6", "tcp6"
	}
	listenUDP := func(port int) (*net.UDPConn, error) {
		return net.ListenUDP(udpNet, &net.UDPAddr{IP: bind.AsSlice(), Port: port})
	}
	media, err := listenUDP(c.MediaPort)
	if err != nil {
		return err
	}
	defer media.Close()
	var turnUDP *net.UDPConn
	if c.TURNPort > 0 {
		turnUDP, err = listenUDP(c.TURNPort)
		if err != nil {
			return err
		}
		defer turnUDP.Close()
	}
	type edgeListener struct {
		listener net.Listener
		kind     byte
	}
	var tcp []edgeListener
	for i, port := range []int{c.TURNPort, c.TURNtlsPort} {
		if port == 0 {
			continue
		}
		ln, e := net.Listen(tcpNet, addr(port))
		if e != nil {
			return e
		}
		defer ln.Close()
		tcp = append(tcp, edgeListener{ln, byte(i + 2)})
	}
	control, err := quic.ListenAddr(addr(c.ControlPort), tlsCfg, edgeQUIC())
	if err != nil {
		return err
	}
	defer control.Close()
	signer := tlsCfg.Certificates[0].PrivateKey.(ed25519.PrivateKey)
	proxy := &edgeProxy{limit: rate.NewLimiter(6<<20, 512<<10)}
	if c.localDevelopment {
		// Chromium may bind its process's sandbox interface, even when it
		// dials a loopback listener. Allow only this host's own addresses in
		// the local fixture, which cannot be attached to a public socket.
		proxy.localPeers = map[netip.Addr]bool{bind: true, netip.MustParseAddr("127.0.0.1"): true, netip.IPv6Loopback(): true}
		for _, a := range func() []net.Addr { x, _ := net.InterfaceAddrs(); return x }() {
			if ip, err := netip.ParsePrefix(a.String()); err == nil {
				proxy.localPeers[ip.Addr().Unmap()] = true
			}
		}
	}
	go proxy.readUDP(ctx, edgeMedia, media)
	if turnUDP != nil {
		go proxy.readUDP(ctx, edgeTURN, turnUDP)
	}
	for _, t := range tcp {
		go proxy.forwardTCP(ctx, t.listener, t.kind)
	}
	for {
		q, e := control.Accept(ctx)
		if e != nil {
			if ctx.Err() != nil {
				return nil
			}
			return e
		}
		w := &edgeWire{quic: q}
		if !q.ConnectionState().SupportsDatagrams.Remote || !proxy.assign(w) {
			_ = q.CloseWithError(0x10, "relay unavailable")
			continue
		}
		go func() {
			stop := context.AfterFunc(ctx, func() { _ = q.CloseWithError(0, "relay stopping") })
			defer stop()
			defer proxy.remove(w)
			defer q.CloseWithError(0, "relay closed")
			go func() {
				for {
					s, e := q.AcceptStream(q.Context())
					if e != nil {
						return
					}
					if e := roleIdentity(q.ConnectionState().TLS.PeerCertificates[0], c.ControlName, x509.ExtKeyUsageClientAuth); e != nil {
						_ = q.CloseWithError(0x10, "Calls control identity expired")
						return
					}
					respondAnnouncement(s, signer, func() edgeAnnouncement {
						return edgeAnnouncement{advertised.String(), c.Region, c.MediaPort, c.TURNPort, c.TURNtlsPort, edgePeerLimit, proxy.count()}
					})
				}
			}()
			_ = w.read(q.Context(), func(d edgeDatagram) {
				if !proxy.permits(w, edgePeerKey{d.kind, d.peer}) || !proxy.limit.AllowN(time.Now(), len(d.data)) {
					return
				}
				if d.kind == edgeMedia {
					_, _ = media.WriteToUDPAddrPort(d.data, d.peer)
				} else if d.kind == edgeTURN && turnUDP != nil {
					_, _ = turnUDP.WriteToUDPAddrPort(d.data, d.peer)
				}
			})
		}()
	}
}

func (p *edgeProxy) forwardTCP(ctx context.Context, listener net.Listener, kind byte) {
	slots := make(chan struct{}, 64)
	for ctx.Err() == nil {
		c, err := listener.Accept()
		if err != nil {
			return
		}
		u, ok := c.RemoteAddr().(*net.TCPAddr)
		if !ok {
			_ = c.Close()
			continue
		}
		ip := u.AddrPort().Addr().Unmap()
		if !(publicIP(ip) || p.localPeers[ip]) {
			_ = c.Close()
			continue
		}
		p.mu.Lock()
		w := p.wire
		p.mu.Unlock()
		if w == nil {
			_ = c.Close()
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			_ = c.Close()
			continue
		}
		go func() {
			defer func() { <-slots }()
			defer c.Close()
			s, e := w.quic.OpenStream()
			if e != nil {
				return
			}
			defer s.Close()
			defer s.CancelRead(0)
			_ = s.SetWriteDeadline(time.Now().Add(3 * time.Second))
			if _, e = s.Write([]byte{kind}); e != nil {
				return
			}
			_ = s.SetWriteDeadline(time.Time{})
			pipeEdgeTCP(w.quic.Context(), c, s)
		}()
	}
}

func pipeEdgeTCP(ctx context.Context, c net.Conn, s *quic.Stream) {
	stop := context.AfterFunc(ctx, func() { _ = c.Close(); s.CancelRead(0); s.CancelWrite(0) })
	defer stop()
	finished := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(s, c); finished <- struct{}{} }()
	go func() { _, _ = io.Copy(c, s); finished <- struct{}{} }()
	<-finished
	_ = c.Close()
	s.CancelRead(0)
	s.CancelWrite(0)
	<-finished
}

type edgeConnector struct {
	notify                func()
	settings              EdgeConfig
	want                  edgeAnnouncement
	clientTLS             *tls.Config
	media, turn           *edgePacketConn
	mu                    sync.RWMutex
	wire                  *edgeWire
	state                 edgeAnnouncement
	seen                  time.Time
	turnLocal, turnsLocal string
	probe                 [32]byte
}

func newEdgeConnector(cfg Config) (*edgeConnector, error) {
	if cfg.Edge.Name == "" {
		return nil, errors.New("Calls edge requires a verified relay-role DNS identity")
	}
	host, port, err := net.SplitHostPort(cfg.Edge.Address)
	ip, ok := specificIP(host)
	n, pErr := strconv.Atoi(port)
	if err != nil || pErr != nil || n < 1 || n > 65535 || !ok || ip.String() != cfg.AdvertiseIP {
		return nil, errors.New("Calls edge control must point to the advertised numeric SFU address and a dedicated port")
	}
	if ip.IsLoopback() && !cfg.LocalDevelopment {
		return nil, errors.New("Calls edge is not publicly routable")
	}
	t, err := edgeTLS(cfg.Edge.CAFile, cfg.Edge.CertFile, cfg.Edge.KeyFile)
	if err != nil {
		return nil, err
	}
	t.ServerName = cfg.Edge.Name
	t.VerifyConnection = func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errors.New("missing Calls relay identity")
		}
		return roleIdentity(cs.PeerCertificates[0], cfg.Edge.Name, x509.ExtKeyUsageServerAuth)
	}
	wantsTLS := 0
	if cfg.TLSCertFile != "" {
		wantsTLS = cfg.TURNtlsPort
	}
	return &edgeConnector{notify: cfg.edgeNotice, settings: *cfg.Edge, want: edgeAnnouncement{Address: cfg.AdvertiseIP, MediaPort: cfg.MediaPort, TURNPort: cfg.TURNPort, TURNtlsPort: wantsTLS}, clientTLS: t}, nil
}

func (c *edgeConnector) send(p edgeDatagram) error {
	c.mu.RLock()
	w := c.wire
	c.mu.RUnlock()
	if w == nil {
		return ErrMediaUnavailable
	}
	return w.send(p)
}

func (c *edgeConnector) status() (edgeAnnouncement, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.state, c.wire != nil && time.Since(c.seen) < 2*heartbeatEvery
}

func (c *edgeConnector) run(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		if err := c.connect(ctx); err == nil || ctx.Err() != nil {
			return
		}
		if time.Since(started) > 2*heartbeatEvery {
			backoff = time.Second
		}
		t := time.NewTimer(backoff)
		backoff = min(backoff*2, 30*time.Second)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (c *edgeConnector) connect(ctx context.Context) error {
	q, err := quic.DialAddr(ctx, c.settings.Address, c.clientTLS, edgeQUIC())
	if err != nil {
		return err
	}
	defer q.CloseWithError(0, "control disconnected")
	if !q.ConnectionState().SupportsDatagrams.Remote {
		return errors.New("Calls relay lacks UDP datagram support")
	}
	w := &edgeWire{quic: q}
	var marker = func(a edgeAnnouncement) {
		c.mu.Lock()
		changed := c.wire != w || c.state.Active >= c.state.Capacity && a.Active < a.Capacity
		c.state = a
		c.seen = time.Now()
		c.wire = w
		c.mu.Unlock()
		if changed && c.notify != nil {
			c.notify()
		}
	}
	done := make(chan error, 1)
	go func() {
		done <- w.read(q.Context(), func(p edgeDatagram) {
			if len(p.data) == 33 && p.data[0] == 0xfe {
				c.mu.RLock()
				expected := c.probe
				c.mu.RUnlock()
				if expected != ([32]byte{}) && bytes.Equal(expected[:], p.data[1:]) {
					p.data[0] = 0xfd
					_ = w.send(p)
				}
				return
			}
			if c.check() != nil {
				return
			}
			if p.kind == edgeMedia {
				c.media.deliver(p)
			} else if p.kind == edgeTURN && c.turn != nil {
				c.turn.deliver(p)
			}
		})
	}()
	a, e := signedAnnouncement(ctx, q, c.want)
	if e != nil {
		return e
	}
	if e = c.verifyPublicUDP(ctx, c.want.MediaPort); e != nil {
		return e
	}
	if c.want.TURNPort != 0 {
		if e = c.verifyPublicUDP(ctx, c.want.TURNPort); e != nil {
			return e
		}
	}
	marker(a)
	defer func() {
		c.mu.Lock()
		c.wire = nil
		c.mu.Unlock()
		if c.notify != nil {
			c.notify()
		}
	}()
	go c.acceptEdgeTCP(q)
	tick := time.NewTicker(heartbeatEvery)
	defer tick.Stop()
	probeAt := time.Now().Add(time.Minute)
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-done:
			return err
		case <-tick.C:
			a, e := signedAnnouncement(ctx, q, c.want)
			if e != nil {
				return e
			}
			if time.Now().After(probeAt) {
				if e = c.verifyPublicUDP(ctx, c.want.MediaPort); e != nil {
					return e
				}
				if c.want.TURNPort != 0 {
					if e = c.verifyPublicUDP(ctx, c.want.TURNPort); e != nil {
						return e
					}
				}
				probeAt = time.Now().Add(time.Minute)
			}
			marker(a)
		}
	}
}

// Probe the announced UDP listener over an independent outbound socket. A
// signed control connection alone would not catch a closed media firewall port.
// There is no external probe service, and the random nonce never leaves NovaBase
// and its configured edge. Real deployments must still prove client networks.
func (c *edgeConnector) verifyPublicUDP(ctx context.Context, port int) error {
	var token [32]byte
	rand.Read(token[:])
	c.mu.Lock()
	c.probe = token
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.probe = [32]byte{}; c.mu.Unlock() }()
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.DialContext(ctx, "udp", net.JoinHostPort(c.want.Address, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	request := append([]byte{0xfe}, token[:]...)
	var response [34]byte
	for i := 0; i < 3; i++ {
		_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
		if _, err := conn.Write(request); err != nil {
			continue
		}
		n, err := conn.Read(response[:])
		if err == nil && n == len(request) && response[0] == 0xfd && bytes.Equal(response[1:n], token[:]) {
			return nil
		}
	}
	return errors.New("Calls public UDP reachability probe was not returned")
}

func (c *edgeConnector) acceptEdgeTCP(q *quic.Conn) {
	for {
		s, err := q.AcceptStream(q.Context())
		if err != nil {
			return
		}
		go func() {
			defer s.Close()
			defer s.CancelRead(0)
			_ = s.SetReadDeadline(time.Now().Add(3 * time.Second))
			var kind [1]byte
			if _, err := io.ReadFull(s, kind[:]); err != nil {
				return
			}
			_ = s.SetReadDeadline(time.Time{})
			target := ""
			if kind[0] == 2 {
				target = c.turnLocal
			} else if kind[0] == 3 {
				target = c.turnsLocal
			}
			if target == "" {
				return
			}
			d := net.Dialer{Timeout: 3 * time.Second}
			conn, err := d.DialContext(q.Context(), "tcp", target)
			if err != nil {
				return
			}
			defer conn.Close()
			pipeEdgeTCP(q.Context(), conn, s)
		}()
	}
}

func (c *edgeConnector) check() error {
	if _, ok := c.status(); !ok {
		return fmt.Errorf("%w: no healthy Calls relay", ErrMediaUnavailable)
	}
	return nil
}
