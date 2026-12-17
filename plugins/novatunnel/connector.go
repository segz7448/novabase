package novatunnel

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	randv2 "math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Connector holds outbound capacity for one tunnel host. Target is a fixed
// numeric loopback address; the relay cannot change it, and no listener is
// opened by the connector. HTTPS authenticates the relay before sending Token.
type Connector struct {
	RelayURL string
	Target   string
	Token    string
	Slots    int
	RootCAs  *x509.CertPool
	OnError  func(error) // called concurrently by slots; must return promptly
}

// NewCredential returns a high-entropy connector secret and its relay digest.
func NewCredential() (token, digest string, err error) {
	var raw [32]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return "", "", err
	}
	token = hex.EncodeToString(raw[:])
	sum := sha256.Sum256([]byte(token))
	return token, hex.EncodeToString(sum[:]), nil
}

func (c Connector) validate() (*url.URL, error) {
	u, err := url.Parse(c.RelayURL)
	if err != nil || u.Scheme != "https" || len(u.Hostname()) > 253 || !hostnameRE.MatchString(strings.ToLower(u.Hostname())) || net.ParseIP(u.Hostname()) != nil ||
		u.User != nil || (u.Path != "" && u.Path != "/") || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("relay must be a bare https://hostname[:port] origin")
	}
	if !validToken(c.Token) {
		return nil, errors.New("invalid connector token")
	}
	h, p, err := net.SplitHostPort(c.Target)
	ip, ipErr := netip.ParseAddr(h)
	port, portErr := strconv.ParseUint(p, 10, 16)
	if err != nil || ipErr != nil || !ip.IsLoopback() || ip.Zone() != "" || portErr != nil || port == 0 {
		return nil, errors.New("target must be numeric loopback IP and port, e.g. 127.0.0.1:3000")
	}
	if c.Slots < 1 || c.Slots > maxSlots {
		return nil, fmt.Errorf("slots must be between 1 and %d", maxSlots)
	}
	return u, nil
}

// Run reconnects indefinitely after transient network failures until ctx is
// canceled. A single connector keeps several independent parked connections.
func (c Connector) Run(ctx context.Context) error {
	u, err := c.validate()
	if err != nil {
		return err
	}
	addr := net.JoinHostPort(u.Hostname(), "443")
	if u.Port() != "" {
		addr = u.Host
	}
	c.run(ctx, u, addr)
	return nil
}

func (c Connector) run(ctx context.Context, u *url.URL, addr string) {
	t := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 8 * time.Second}, Config: &tls.Config{
		ServerName: u.Hostname(), RootCAs: c.RootCAs, MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
	}}
	var wg sync.WaitGroup
	for range c.Slots {
		wg.Go(func() {
			delay := 200 * time.Millisecond
			for ctx.Err() == nil {
				ordinary, err := c.serveOne(ctx, t, addr, u.Host)
				if ctx.Err() != nil {
					return
				}
				if err != nil && c.OnError != nil {
					c.OnError(err)
				}
				if ordinary {
					delay = 200 * time.Millisecond
				}
				jitter := randv2.N(delay / 2)
				timer := time.NewTimer(delay + jitter)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				if !ordinary {
					delay = min(2*delay, 15*time.Second)
				}
			}
		})
	}
	wg.Wait()
}

func (c Connector) serveOne(ctx context.Context, dialer *tls.Dialer, addr, host string) (bool, error) {
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false, fmt.Errorf("connect to relay: %w", err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: %s\r\nAuthorization: Bearer %s\r\n\r\n", controlPath, host, protocol, c.Token); err != nil {
		return false, errors.New("could not write connector handshake")
	}
	capRead := &io.LimitedReader{R: conn, N: 16 << 10}
	br := bufio.NewReader(capRead)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		return false, errors.New("invalid connector handshake")
	}
	if resp.StatusCode != http.StatusSwitchingProtocols || !headerToken(resp.Header.Values("Connection"), "upgrade") || !strings.EqualFold(resp.Header.Get("Upgrade"), protocol) {
		return false, fmt.Errorf("relay rejected connector (HTTP %d)", resp.StatusCode)
	}
	capRead.N = math.MaxInt64
	_ = conn.SetDeadline(time.Now().Add(idleTime + 10*time.Second))
	if _, err := br.Peek(1); err != nil {
		return true, nil
	} // expired parked slot, or relay restarted

	// Open the app socket only once a request actually arrives. The remote
	// peer never specifies a local address, URL, or executable.
	local, err := (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, "tcp", c.Target)
	if err != nil {
		return true, fmt.Errorf("local HTTP origin unavailable: %w", err)
	}
	defer local.Close()
	stopLocal := context.AfterFunc(ctx, func() { _ = local.Close() })
	defer stopLocal()
	deadline := time.Now().Add(sessionTime)
	_ = conn.SetDeadline(deadline)
	_ = local.SetDeadline(deadline)
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(local, br)
		_ = local.(*net.TCPConn).CloseWrite()
		close(done)
	}()
	_, _ = io.Copy(conn, local)
	_ = conn.Close()
	_ = local.Close()
	<-done
	return true, nil
}
