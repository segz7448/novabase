package calls

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"github.com/pion/turn/v5"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

func edgeTestCredentials(t *testing.T) (ca, relay, relayKey, control, controlKey string) {
	t.Helper()
	dir := t.TempDir()
	encode := func(path, kind string, b []byte) string {
		file := filepath.Join(dir, path)
		if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: b}), 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	key := func() (ed25519.PublicKey, ed25519.PrivateKey) {
		p, k, e := ed25519.GenerateKey(rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		return p, k
	}
	rootPub, rootKey := key()
	base := x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign}
	der, e := x509.CreateCertificate(rand.Reader, &base, &base, rootPub, rootKey)
	if e != nil {
		t.Fatal(e)
	}
	ca = encode("ca.pem", "CERTIFICATE", der)
	issue := func(i int64, name string, use x509.ExtKeyUsage) (string, string) {
		p, k := key()
		leaf := x509.Certificate{SerialNumber: big.NewInt(i), DNSNames: []string{name}, NotBefore: base.NotBefore, NotAfter: base.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{use}}
		der, e := x509.CreateCertificate(rand.Reader, &leaf, &base, p, rootKey)
		if e != nil {
			t.Fatal(e)
		}
		kder, e := x509.MarshalPKCS8PrivateKey(k)
		if e != nil {
			t.Fatal(e)
		}
		return encode(name+".pem", "CERTIFICATE", der), encode(name+".key", "PRIVATE KEY", kder)
	}
	relay, relayKey = issue(2, "relay.test", x509.ExtKeyUsageServerAuth)
	control, controlKey = issue(3, "control.test", x509.ExtKeyUsageClientAuth)
	return
}

func udpPort(t *testing.T, ip string) int {
	t.Helper()
	c, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip)})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

func waitEdge(t *testing.T, until func() bool) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if until() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("Calls edge state did not settle")
}

func TestCallsRelaySignedControlAndDatagrams(t *testing.T) {
	ca, relayCert, relayKey, controlCert, controlKey := edgeTestCredentials(t)
	const edgeIP = "127.0.0.2"
	p, mp := udpPort(t, edgeIP), udpPort(t, edgeIP)
	for mp == p || mp >= defaultRelayMin && mp <= defaultRelayMax {
		mp = udpPort(t, edgeIP)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- RunEdgeNode(ctx, EdgeNodeConfig{BindIP: edgeIP, AdvertiseIP: edgeIP, ControlName: "control.test", Region: "fixture", ControlPort: p, MediaPort: mp, CAFile: ca, CertFile: relayCert, KeyFile: relayKey, localDevelopment: true})
	}()
	cfg := Config{BindIP: "127.0.0.1", AdvertiseIP: edgeIP, MediaPort: mp, LocalDevelopment: true, Edge: &EdgeConfig{Address: net.JoinHostPort(edgeIP, strconv.Itoa(p)), Name: "relay.test", CAFile: ca, CertFile: controlCert, KeyFile: controlKey}}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	waitEdge(t, func() bool { return s.edge.check() == nil })
	a, healthy := s.edge.status()
	if !healthy || a.Region != "fixture" || a.Capacity <= 0 {
		t.Fatalf("invalid relay status %+v", a)
	}
	if s.MediaAddress() != net.JoinHostPort(edgeIP, strconv.Itoa(mp)) {
		t.Fatal(s.MediaAddress())
	}
	raw, err := net.DialUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, &net.UDPAddr{IP: net.ParseIP(edgeIP), Port: mp})
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	// The inbound payload is intentionally synthetic; it exercises both the
	// actual public-side UDP socket and fragment transport, not SFU decoding.
	msg := bytes.Repeat([]byte{0xaf}, 2407)
	if _, err = raw.Write(msg); err != nil {
		t.Fatal(err)
	}

	// The relay forwards replies only to observed ingress endpoint tuples.
	peer := raw.LocalAddr().(*net.UDPAddr).AddrPort()
	_ = raw.SetReadDeadline(time.Now().Add(2 * time.Second))
	for i := 0; i < 8; i++ {
		if err = s.edge.send(edgeDatagram{edgeMedia, peer, msg}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	b := make([]byte, 4096)
	n, err := raw.Read(b)
	if err != nil || !bytes.Equal(msg, b[:n]) {
		t.Fatalf("relayed datagram len=%d error=%v", n, err)
	}
	t.Logf("signed relay reported capacity=%d and forwarded %d-byte datagram across QUIC", a.Capacity, n)
	stop()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	waitEdge(t, func() bool { return errors.Is(s.edge.check(), ErrMediaUnavailable) })
	if s.MediaAddress() != "" {
		t.Fatal("offline relay still advertised")
	}
}

func TestCallsAlternateConfigurationRejectsSameIngressAndUntrustedAddresses(t *testing.T) {
	base := Config{BindIP: "127.0.0.1", AdvertiseIP: "8.8.8.8", MediaPort: 50000, TURNPort: 3478, Edge: &EdgeConfig{Address: "8.8.8.8:5443", Name: "edge.primary.test"}}
	for _, alt := range []AlternateEdge{
		{Address: "8.8.8.8:6550", Identity: "other.test"},
		{Address: "9.9.9.9:5443", Identity: "edge.PRIMARY.test"},
		{Address: "10.10.10.10:5443", Identity: "private.test"},
		{Address: "9.9.9.9:5443", Identity: "*.test"},
		{Address: "9.9.9.9:0", Identity: "invalid-port.test"},
	} {
		cfg := base
		cfg.AlternateEdges = []AlternateEdge{alt}
		if _, err := cfg.routeConfigs(); err == nil {
			t.Fatalf("accepted invalid standby %+v", alt)
		}
	}
	base.AlternateEdges = []AlternateEdge{{Address: "2606:4700::1111", Identity: "v6.test"}}
	if _, err := base.routeConfigs(); err == nil {
		t.Fatal("accepted unbracketed IPv6 without port")
	}
	base.AlternateEdges = []AlternateEdge{{Address: "[2606:4700::1111]:5443", Identity: "v6.test"}}
	cfgs, err := base.routeConfigs()
	if err != nil || len(cfgs) != 2 || cfgs[1].BindIP != "::1" || cfgs[1].MediaPort != 50000 {
		t.Fatalf("mixed-family failover configuration: %v %v", cfgs, err)
	}
}

func TestCallsRelayRolesRejectWrongNameWrongRoleAndWildcard(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	cert := &x509.Certificate{PublicKey: pub, DNSNames: []string{"relay.test"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Minute)}
	if err := roleIdentity(cert, "relay.test", x509.ExtKeyUsageServerAuth); err != nil {
		t.Fatal(err)
	}
	if err := roleIdentity(cert, "other.test", x509.ExtKeyUsageServerAuth); err == nil {
		t.Fatal("wrong relay identity accepted")
	}
	if err := roleIdentity(cert, "relay.test", x509.ExtKeyUsageClientAuth); err == nil {
		t.Fatal("relay certificate accepted as control role")
	}
	cert.DNSNames = []string{"*.test"}
	if err := roleIdentity(cert, "relay.test", x509.ExtKeyUsageServerAuth); err == nil {
		t.Fatal("wildcard accepted as an exact admitted role")
	}
}

func TestCallsRouteRetirementRevokesSessionAndTURN(t *testing.T) {
	s, err := New(Config{BindIP: "127.0.0.1", LocalDevelopment: true, TURNPort: udpPort(t, "127.0.0.1"), RelayMin: 24000, RelayMax: 24127})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ticket, err := s.Join("room", "user:old", "Old")
	if err != nil {
		t.Fatal(err)
	}
	if len(ticket.ICEServers) != 1 {
		t.Fatal("missing test TURN grant")
	}
	name := ticket.ICEServers[0].Username
	s.mu.Lock()
	active, _ := s.turnAuthLocked(name, time.Now())
	s.mu.Unlock()
	if active == nil {
		t.Fatal("initial grant missing")
	}
	s.ResetSessions()
	s.mu.Lock()
	active, _ = s.turnAuthLocked(name, time.Now())
	s.mu.Unlock()
	if active != nil {
		t.Fatal("retired generation authorized an old TURN grant")
	}
	if _, err = s.Roster("room", "user:old", ticket.ID); !errors.Is(err, ErrMissing) {
		t.Fatalf("retired session not revoked: %v", err)
	}
}

func TestCallsTURNtlsThroughFirstPartyRelay(t *testing.T) {
	ca, relayCert, relayKey, controlCert, controlKey := edgeTestCredentials(t)
	browserCert, browserKey, browserTrust := testCertificate(t)
	const edgeIP = "127.0.0.2"
	ln, e := net.Listen("tcp4", edgeIP+":0")
	if e != nil {
		t.Fatal(e)
	}
	tlsPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	control, media := udpPort(t, edgeIP), udpPort(t, edgeIP)
	for control == media || control == tlsPort || media == tlsPort {
		control, media = udpPort(t, edgeIP), udpPort(t, edgeIP)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- RunEdgeNode(ctx, EdgeNodeConfig{BindIP: edgeIP, AdvertiseIP: edgeIP, ControlName: "control.test", ControlPort: control, MediaPort: media, TURNtlsPort: tlsPort, CAFile: ca, CertFile: relayCert, KeyFile: relayKey, localDevelopment: true})
	}()
	s, e := New(Config{BindIP: "127.0.0.1", AdvertiseIP: edgeIP, MediaPort: media, TURNtlsPort: tlsPort, TLSCertFile: browserCert, TLSKeyFile: browserKey, LocalDevelopment: true, RelayMin: 24000, RelayMax: 24127, Edge: &EdgeConfig{Address: net.JoinHostPort(edgeIP, strconv.Itoa(control)), Name: "relay.test", CAFile: ca, CertFile: controlCert, KeyFile: controlKey}})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	waitEdge(t, func() bool { return s.edge.check() == nil })
	addr := net.JoinHostPort(edgeIP, strconv.Itoa(tlsPort))
	ticket, e := s.Join("fixture", "fixture:user", "Test")
	if e != nil {
		t.Fatal(e)
	}
	if len(ticket.ICEServers) != 1 || !slices.Contains(ticket.ICEServers[0].URLs, "turns:"+addr+"?transport=tcp") {
		t.Fatalf("missing TURNS route: %v", ticket.ICEServers)
	}
	allocate := func() error {
		conn, e := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", addr, &tls.Config{RootCAs: browserTrust, MinVersion: tls.VersionTLS12})
		if e != nil {
			return e
		}
		defer conn.Close()
		client, e := turn.NewClient(&turn.ClientConfig{TURNServerAddr: addr, Username: ticket.ICEServers[0].Username, Password: ticket.ICEServers[0].Credential.(string), Conn: turn.NewSTUNConn(conn), RTO: 50 * time.Millisecond})
		if e != nil {
			return e
		}
		defer client.Close()
		if e = client.Listen(); e != nil {
			return e
		}
		relayed, e := client.Allocate()
		if e != nil {
			return e
		}
		return relayed.Close()
	}
	if e = allocate(); e != nil {
		t.Fatal("TURN TLS over the edge could not allocate", e)
	}
	s.mu.Lock()
	s.sessions[ticket.ID].turnCurrent.until = time.Now().Add(-time.Second)
	s.mu.Unlock()
	if e = allocate(); e == nil {
		t.Fatal("expired grant was accepted through public-facing edge fixture")
	}
	stop()
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	t.Log("authenticated TLS TURN allocation passed through separate relay; same expired credentials were rejected")
}
