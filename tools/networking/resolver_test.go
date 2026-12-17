package networking

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

type testDNS struct {
	addr     string
	udp, tcp atomic.Int32
}

func testServer(t *testing.T, dropUDP bool, respond func(*dnsmessage.Message)) *testDNS {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p, err := net.ListenPacket("udp4", l.Addr().String())
	if err != nil {
		l.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close(); l.Close() })
	s := &testDNS{addr: l.Addr().String()}
	process := func(b []byte) []byte {
		var m dnsmessage.Message
		if m.Unpack(b) != nil {
			return nil
		}
		m.Response = true
		m.RecursionAvailable = true
		m.Additionals = nil
		respond(&m)
		out, _ := m.Pack()
		return out
	}
	go func() {
		b := make([]byte, 4096)
		for {
			n, a, err := p.ReadFrom(b)
			if err != nil {
				return
			}
			s.udp.Add(1)
			if !dropUDP {
				if b := process(b[:n]); b != nil {
					_, _ = p.WriteTo(b, a)
				}
			}
		}
	}()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s.tcp.Add(1)
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(time.Second))
				b, err := readFrame(c)
				if err == nil {
					if reply := process(b); reply != nil {
						_ = writeFrame(c, reply)
					}
				}
			}()
		}
	}()
	return s
}

func answer(m *dnsmessage.Message) {
	q := m.Questions[0]
	h := dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, Type: q.Type, TTL: 2}
	switch q.Type {
	case dnsmessage.TypeA:
		m.Answers = append(m.Answers, dnsmessage.Resource{Header: h, Body: &dnsmessage.AResource{A: [4]byte{192, 0, 2, 24}}})
	case dnsmessage.TypeAAAA:
		m.Answers = append(m.Answers, dnsmessage.Resource{Header: h, Body: &dnsmessage.AAAAResource{AAAA: [16]byte{0x20, 1, 0xd, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 40}}})
	}
}

func testLookup(t *testing.T, r *Resolver) {
	t.Helper()
	ips, err := r.LookupIPAddr(t.Context(), "smtp.novabase.test.")
	if err != nil || len(ips) != 2 {
		t.Fatalf("lookup got %v, %v", ips, err)
	}
}

func TestAndroidMissingResolvConfNoImplicitLoopback(t *testing.T) {
	s := testServer(t, false, answer)
	r := New(Config{TimeoutMS: 600}, true)
	r.native = filepath.Join(t.TempDir(), "nonexistent")
	dial := r.dial
	r.dial = func(ctx context.Context, n, a string) (net.Conn, error) {
		if n == "unix" {
			return dial(ctx, n, a)
		}
		if a != "1.1.1.1:53" {
			t.Errorf("unexpected resolver %s", a)
			return nil, errUnavailable
		}
		return dial(ctx, n, s.addr)
	}
	testLookup(t, r)
	if r.Status().Mode != "android-auto" || r.Status().CacheSize != 2 {
		t.Fatalf("unexpected diagnostics: %+v", r.Status())
	}
}

func TestUDPBlockedTCPFallback(t *testing.T) {
	s := testServer(t, true, answer)
	r := New(Config{Mode: "manual", Resolvers: []string{s.addr}, TimeoutMS: 500}, false)
	testLookup(t, r)
	if s.udp.Load() == 0 || s.tcp.Load() == 0 {
		t.Fatalf("expected UDP then TCP, got %d/%d", s.udp.Load(), s.tcp.Load())
	}
}

func TestResolverFailover(t *testing.T) {
	bad := testServer(t, false, func(m *dnsmessage.Message) { m.RCode = dnsmessage.RCodeServerFailure })
	good := testServer(t, false, answer)
	r := New(Config{Mode: "manual", Resolvers: []string{bad.addr, good.addr}, TimeoutMS: 600}, false)
	testLookup(t, r)
	if bad.udp.Load() == 0 || good.udp.Load() == 0 {
		t.Fatal("both resolvers must be tried")
	}
}

func TestResolverTimeout(t *testing.T) {
	r := New(Config{Mode: "manual", Resolvers: []string{"192.0.2.1"}, TimeoutMS: 250}, false)
	r.dial = func(ctx context.Context, _, _ string) (net.Conn, error) { <-ctx.Done(); return nil, ctx.Err() }
	start := time.Now()
	_, err := r.LookupIPAddr(t.Context(), "timeout.novabase.test.")
	if err == nil || time.Since(start) > 650*time.Millisecond {
		t.Fatalf("timeout %v after %s", err, time.Since(start))
	}
}

func TestCNAMECacheHitExpiryAndNegativeAnswer(t *testing.T) {
	s := testServer(t, false, func(m *dnsmessage.Message) {
		q := m.Questions[0]
		switch q.Name.String() {
		case "smtp.novabase.test.":
			m.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeCNAME, Class: q.Class, TTL: 1}, Body: &dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName("relay.novabase.test.")}}}
		case "missing.novabase.test.":
			m.RCode = dnsmessage.RCodeNameError
			m.Authorities = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName("novabase.test."), Type: dnsmessage.TypeSOA, Class: q.Class, TTL: 2}, Body: &dnsmessage.SOAResource{NS: dnsmessage.MustNewName("ns.novabase.test."), MBox: dnsmessage.MustNewName("abuse.novabase.test."), MinTTL: 2}}}
		default:
			answer(m)
		}
	})
	r := New(Config{Mode: "manual", Resolvers: []string{s.addr}, TimeoutMS: 700}, false)
	testLookup(t, r)
	first := s.udp.Load()
	if first != 4 {
		t.Errorf("expected CNAME and target queries for both families, got %d", first)
	}
	testLookup(t, r)
	if s.udp.Load() != first {
		t.Fatal("cache hit dialed upstream")
	}
	time.Sleep(1050 * time.Millisecond)
	testLookup(t, r)
	if s.udp.Load() != first*2 {
		t.Fatal("expired entry was reused")
	}
	for i := 0; i < 2; i++ {
		_, err := r.LookupIPAddr(t.Context(), "missing.novabase.test.")
		var dns *net.DNSError
		if !errors.As(err, &dns) || !dns.IsNotFound {
			t.Fatalf("negative lookup: %v", err)
		}
	}
	if s.udp.Load() != first*2+2 {
		t.Fatal("negative cache did not prevent retry")
	}
}

func TestAndroidUsesNetdWithoutPublicFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Android unix socket fixture")
	}
	path := filepath.Join(t.TempDir(), "dnsproxyd")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var networkID, queries atomic.Uint32
	networkID.Store(100)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(time.Second))
				var b [1]byte
				var cmd []byte
				for {
					if _, err := conn.Read(b[:]); err != nil {
						return
					}
					if b[0] == 0 {
						break
					}
					cmd = append(cmd, b[0])
				}
				if string(cmd) == "getdnsnetid 0" {
					_, _ = conn.Write([]byte("222\x00"))
					_ = binary.Write(conn, binary.BigEndian, networkID.Load())
					return
				}
				text, present := strings.CutPrefix(string(cmd), "resnsend 0 0 ")
				if !present {
					return
				}
				q, err := base64.StdEncoding.DecodeString(text)
				if err != nil {
					return
				}
				var m dnsmessage.Message
				if m.Unpack(q) != nil {
					return
				}
				queries.Add(1)
				m.Response = true
				m.RecursionAvailable = true
				answer(&m)
				packet, _ := m.Pack()
				_ = binary.Write(conn, binary.BigEndian, uint32(0))
				_ = binary.Write(conn, binary.BigEndian, uint32(len(packet)))
				_, _ = conn.Write(packet)
			}()
		}
	}()
	r := New(Config{TimeoutMS: 600}, true)
	r.native = path
	dial := r.dial
	r.dial = func(ctx context.Context, n, a string) (net.Conn, error) {
		if n != "unix" {
			t.Errorf("netd available but dialed a public resolver")
			return nil, errUnavailable
		}
		return dial(ctx, n, a)
	}
	testLookup(t, r)
	testLookup(t, r)
	if queries.Load() != 2 {
		t.Fatalf("cache not used, got %d native requests", queries.Load())
	}
	networkID.Store(101)
	r.mu.Lock()
	r.checked = time.Time{}
	r.mu.Unlock()
	testLookup(t, r)
	if queries.Load() != 4 {
		t.Fatalf("cache was not invalidated after default network changed: %d", queries.Load())
	}
}

func TestAutomaticAndOptionalResolverModes(t *testing.T) {
	off := false
	for _, c := range []struct {
		cfg     Config
		android bool
		mode    string
		enabled bool
	}{
		{Config{}, false, "system", false},
		{Config{}, true, "android-auto", true},
		{Config{Enabled: &off}, true, "android-system", false},
		{Config{Enabled: &off, Mode: "manual", Resolvers: []string{"1.1.1.1"}}, false, "system", false},
		{Config{Mode: "manual", Resolvers: []string{"1.1.1.1"}}, false, "manual", true},
	} {
		r := New(c.cfg, c.android)
		s := r.Status()
		if s.Mode != c.mode || s.Enabled != c.enabled {
			t.Fatalf("%+v", s)
		}
	}
}
