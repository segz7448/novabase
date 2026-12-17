package calls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/pion/sdp/v3"
	"github.com/pion/turn/v5"
)

func TestCallCapacityAndRoomIdentity(t *testing.T) {
	s, err := New(Config{BindIP: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	first, err := s.Join("room-a", "owner", "First")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Join("room-b", "owner", "Second")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Join("room-b", "owner", "Third"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Join("room-b", "owner", "Fourth"); !errors.Is(err, ErrCapacity) {
		t.Fatalf("per-account limit: %v", err)
	}
	for i := 1; i < MaxRoomParticipants; i++ {
		if _, err := s.Join("room-a", strconv.Itoa(i), "Participant"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Join("room-a", "another-owner", "Overflow"); !errors.Is(err, ErrCapacity) {
		t.Fatalf("room limit: %v", err)
	}
	if _, err := s.Roster("room-b", "owner", first.ID); !errors.Is(err, ErrMissing) {
		t.Fatal("room crossover", err)
	}
	if _, err := s.Roster("room-a", "different-owner", first.ID); !errors.Is(err, ErrMissing) {
		t.Fatal("owner crossover", err)
	}
	if roster, err := s.Roster("room-a", "owner", first.ID); err != nil || len(roster) != MaxRoomParticipants {
		t.Fatalf("room roster: %v %v", roster, err)
	}
	s.Evict("room-a", map[string]bool{"owner": true})
	if roster, err := s.Roster("room-a", "owner", first.ID); err != nil || len(roster) != 1 {
		t.Fatalf("after eviction: %v %v", roster, err)
	}
	if roster, err := s.Roster("room-b", "owner", other.ID); err != nil || len(roster) != 2 {
		t.Fatalf("unrelated room changed: %v %v", roster, err)
	}
	s.mu.Lock()
	s.sessions[first.ID].expires = time.Now().Add(-time.Second)
	s.mu.Unlock()
	if _, err := s.Roster("room-a", "owner", first.ID); !errors.Is(err, ErrMissing) {
		t.Fatalf("expired session renewed: %v", err)
	}
}

func TestOfferCandidateFilter(t *testing.T) {
	s := &Server{cfg: Config{BindIP: "10.0.0.1", AdvertiseIP: "198.51.100.77", RelayMin: 55000, RelayMax: 55511}, mediaPort: 50000}
	candidates := []sdp.Attribute{
		{Key: "candidate", Value: "1 1 udp 255 untrusted.local 5353 typ host"},
		{Key: "candidate", Value: "2 1 udp 255 192.168.1.2 5001 typ host"},
		{Key: "candidate", Value: "3 1 udp 255 127.0.0.1 8080 typ relay"},
		{Key: "candidate", Value: "4 1 udp 255 127.0.0.1 55001 typ host"},
		{Key: "candidate", Value: "5 1 udp 255 127.0.0.1 55001 typ relay"},
		{Key: "candidate", Value: "6 1 udp 255 203.0.113.21 53001 typ srflx"},
	}
	allowed := s.filterCandidates(candidates)
	if len(allowed) != 2 || allowed[0].Value[0] != '5' || allowed[1].Value[0] != '6' {
		t.Fatalf("unexpected candidates: %v", allowed)
	}
}

func TestRelaySocketOnlyReachesConfiguredMediaPort(t *testing.T) {
	media, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	p, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	address := media.LocalAddr().(*net.UDPAddr)
	advertised := &net.UDPAddr{IP: net.ParseIP("198.51.100.77"), Port: address.Port}
	relay := &relayConn{PacketConn: p, local: address, advertised: advertised}
	if _, err := relay.WriteTo([]byte("blocked"), &net.UDPAddr{IP: advertised.IP, Port: address.Port + 1}); err == nil {
		t.Fatal("allowed wrong port")
	}
	if _, err := relay.WriteTo([]byte("blocked"), &net.UDPAddr{IP: net.ParseIP("198.51.100.78"), Port: address.Port}); err == nil {
		t.Fatal("allowed wrong IP")
	}
	if _, err := relay.WriteTo([]byte("fixture"), advertised); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 16)
	_ = media.SetDeadline(time.Now().Add(time.Second))
	n, source, err := media.ReadFromUDP(b)
	if err != nil || string(b[:n]) != "fixture" {
		t.Fatalf("read SFU packet: %q %v", b[:n], err)
	}
	if _, err := media.WriteToUDP([]byte("reply"), source); err != nil {
		t.Fatal(err)
	}
	_ = relay.SetDeadline(time.Now().Add(time.Second))
	n, from, err := relay.ReadFrom(b)
	if err != nil || string(b[:n]) != "reply" || !sameUDP(from, advertised) {
		t.Fatalf("translated relay reply: %q %v %v", b[:n], from, err)
	}
}

func TestTURNSCertificateAndSessionAuthentication(t *testing.T) {
	certPath, keyPath, ca := testCertificate(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	s, err := New(Config{BindIP: "127.0.0.1", TLSCertFile: certPath, TLSKeyFile: keyPath, TURNtlsPort: port})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ticket, err := s.Join("fixture", "member", "Member")
	if err != nil {
		t.Fatal(err)
	}
	if len(ticket.ICEServers) != 1 || len(ticket.ICEServers[0].URLs) != 1 || ticket.ICEServers[0].URLs[0] != "turns:127.0.0.1:"+strconv.Itoa(port)+"?transport=tcp" {
		t.Fatal("missing TLS endpoint", ticket.ICEServers)
	}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	tlsConfig := &tls.Config{RootCAs: ca, MinVersion: tls.VersionTLS12}
	allocate := func(password string) error {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp4", address, tlsConfig)
		if err != nil {
			return err
		}
		defer conn.Close()
		client, err := turn.NewClient(&turn.ClientConfig{
			TURNServerAddr: address, Username: ticket.ID, Password: password, Conn: turn.NewSTUNConn(conn), RTO: 20 * time.Millisecond,
		})
		if err != nil {
			return err
		}
		defer client.Close()
		if err := client.Listen(); err != nil {
			return err
		}
		pc, err := client.Allocate()
		if err != nil {
			return err
		}
		return pc.Close()
	}
	password, ok := ticket.ICEServers[0].Credential.(string)
	if !ok {
		t.Fatal("credential is not a password")
	}
	if err := allocate("incorrect"); err == nil {
		t.Fatal("wrong TURN password accepted")
	}
	if err := allocate(password); err != nil {
		t.Fatalf("valid TLS TURN allocation: %v", err)
	}
	if err := s.Leave("fixture", "member", ticket.ID); err != nil {
		t.Fatal(err)
	}
	if err := allocate(password); err == nil {
		t.Fatal("ended session may allocate TURN")
	}
}

func testCertificate(t *testing.T) (string, string, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	fixture := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "NovaBase test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	cert, err := x509.CreateCertificate(rand.Reader, fixture, fixture, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	certPath, keyPath := filepath.Join(root, "cert.pem"), filepath.Join(root, "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("could not load fixture cert")
	}
	return certPath, keyPath, roots
}
