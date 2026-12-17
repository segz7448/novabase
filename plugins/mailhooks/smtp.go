package mailhooks

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/mail"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

var errInvalidMail = errors.New("malformed message headers")

const (
	burstPerMinute   = 30
	burstTotalMinute = 300
	maxMessageTime   = 4 * time.Minute
	commandTime      = 30 * time.Second
	dataTime         = 75 * time.Second
	maxSMTPClients   = 64
	maxPerIP         = 8
	maxRecipients    = 8
)

type smtpServer struct {
	listener   net.Listener
	name       string
	routes     map[string]string
	tlsConfig  *tls.Config
	requireTLS bool
	maxBytes   int
	receive    func(string, []string, []byte) error

	mu           sync.Mutex
	closing      bool
	connections  map[net.Conn]struct{}
	peers        map[netip.Addr]int
	wg           sync.WaitGroup
	window       time.Time
	windowTotal  int
	windowCounts map[netip.Addr]int
}

func (s *smtpServer) run() error {
	for {
		c, err := s.listener.Accept()
		if err != nil {
			return err
		}
		host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
		peer, _ := netip.ParseAddr(host)
		peer = peer.Unmap().WithZone("")
		s.mu.Lock()
		if s.closing || len(s.connections) >= maxSMTPClients || s.peers[peer] >= maxPerIP {
			s.mu.Unlock()
			// Do not create unbounded rejection goroutines under load.
			_ = c.Close()
			continue
		}
		s.peers[peer]++
		s.connections[c] = struct{}{}
		s.wg.Go(func() {
			defer c.Close()
			defer func() {
				s.mu.Lock()
				delete(s.connections, c)
				s.peers[peer]--
				if s.peers[peer] == 0 {
					delete(s.peers, peer)
				}
				s.mu.Unlock()
			}()
			s.session(c, peer)
		})
		s.mu.Unlock()
	}
}

func (s *smtpServer) close() {
	s.mu.Lock()
	s.closing = true
	_ = s.listener.Close()
	for conn := range s.connections {
		_ = conn.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func line(br *bufio.Reader, max int) ([]byte, error) {
	data, err := br.ReadSlice('\n')
	if err != nil {
		return nil, err
	}
	if len(data) > max || len(data) < 2 || data[len(data)-2] != '\r' || bytes.ContainsAny(data[:len(data)-2], "\x00\r") {
		return nil, errors.New("invalid SMTP line")
	}
	return data[:len(data)-2], nil
}

// Charge before reading DATA, so rate limits also apply to invalid payloads.
func (s *smtpServer) allowData(peer netip.Addr) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.window.IsZero() || now.Sub(s.window) >= time.Minute {
		s.window, s.windowTotal, s.windowCounts = now, 0, map[netip.Addr]int{}
	}
	if s.closing || s.windowTotal >= burstTotalMinute || s.windowCounts[peer] >= burstPerMinute {
		return false
	}
	s.windowTotal++
	s.windowCounts[peer]++
	return true
}

func (s *smtpServer) session(original net.Conn, peer netip.Addr) {
	conn := original
	reader := bufio.NewReaderSize(conn, 1024)
	expires := time.Now().Add(maxMessageTime)
	send := func(msg string) bool {
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, err := io.WriteString(conn, msg+"\r\n")
		return err == nil
	}
	if !send("220 " + s.name + " ESMTP NovaBase") {
		return
	}
	var hello, esmtp, encrypted, senderSet bool
	var sender string
	var recipients []string
	reset := func() { sender, senderSet, recipients = "", false, nil }
	for range 200 {
		_ = conn.SetReadDeadline(earlier(expires, time.Now().Add(commandTime)))
		buf, err := line(reader, 512)
		if err != nil {
			return
		}
		command, arg, _ := strings.Cut(string(buf), " ")
		arg = strings.TrimLeft(arg, " ")
		switch strings.ToUpper(command) {
		case "EHLO", "HELO":
			if arg == "" || strings.ContainsAny(arg, " \t") {
				if !send("501 Greeting requires a hostname") {
					return
				}
				continue
			}
			hello, esmtp = true, strings.EqualFold(command, "EHLO")
			reset()
			if esmtp {
				msg := fmt.Sprintf("250-%s\r\n250-SIZE %d\r\n250-8BITMIME", s.name, s.maxBytes)
				if s.tlsConfig != nil && !encrypted {
					msg += "\r\n250-STARTTLS"
				}
				if !send(msg + "\r\n250 HELP") {
					return
				}
			} else if !send("250 " + s.name) {
				return
			}
		case "STARTTLS":
			if !hello || !esmtp || arg != "" || encrypted || s.tlsConfig == nil {
				if !send("503 STARTTLS unavailable") {
					return
				}
				continue
			}
			if reader.Buffered() != 0 {
				_ = send("554 STARTTLS cannot be pipelined")
				return
			}
			if !send("220 Ready to start TLS") {
				return
			}
			tlsConn := tls.Server(conn, s.tlsConfig)
			_ = tlsConn.SetDeadline(earlier(expires, time.Now().Add(8*time.Second)))
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			conn, reader = tlsConn, bufio.NewReaderSize(tlsConn, 1024)
			hello, esmtp, encrypted = false, false, true
			reset()
		case "MAIL":
			if !hello || senderSet {
				if !send("503 Send a greeting or reset the transaction first") {
					return
				}
				continue
			}
			if s.requireTLS && !encrypted {
				if !send("530 STARTTLS required") {
					return
				}
				continue
			}
			address, opts, ok := smtpPath(arg, "FROM:", true)
			if !ok {
				if !send("501 Invalid sender path") {
					return
				}
				continue
			}
			unsupported := false
			oversized := false
			seen := map[string]bool{}
			for _, opt := range strings.Fields(opts) {
				k, v, hasValue := strings.Cut(strings.ToUpper(opt), "=")
				if !esmtp || !hasValue || seen[k] {
					unsupported = true
					break
				}
				seen[k] = true
				switch k {
				case "SIZE":
					size, err := strconv.ParseUint(v, 10, 64)
					if err != nil {
						unsupported = true
					} else if size > uint64(s.maxBytes) {
						oversized = true
					}
				case "BODY":
					unsupported = v != "8BITMIME" && v != "7BIT"
				default:
					unsupported = true
				}
				if unsupported {
					break
				}
			}
			if unsupported {
				if !send("555 Unsupported MAIL parameter") {
					return
				}
				continue
			}
			if oversized {
				if !send("552 Message too large") {
					return
				}
				continue
			}
			sender, senderSet = address, true
			if !send("250 Sender accepted") {
				return
			}
		case "RCPT":
			if !senderSet {
				if !send("503 Send MAIL first") {
					return
				}
				continue
			}
			address, opts, ok := smtpPath(arg, "TO:", false)
			if !ok {
				if !send("501 Invalid recipient path") {
					return
				}
				continue
			}
			if opts != "" {
				if !send("555 Unsupported RCPT parameter") {
					return
				}
				continue
			}
			address = strings.ToLower(address)
			if _, ok := s.routes[address]; !ok {
				if !send("550 No such local recipient") {
					return
				}
				continue
			}
			if !contains(recipients, address) {
				if len(recipients) >= maxRecipients {
					if !send("452 Too many recipients") {
						return
					}
					continue
				}
				recipients = append(recipients, address)
			}
			if !send("250 Recipient accepted") {
				return
			}
		case "DATA":
			if arg != "" || !senderSet || len(recipients) == 0 {
				if !send("503 Send MAIL and a valid RCPT first") {
					return
				}
				continue
			}
			if !s.allowData(peer) {
				_ = send("452 Server busy; try again later")
				return
			}
			if !send("354 End data with <CRLF>.<CRLF>") {
				return
			}
			_ = conn.SetReadDeadline(earlier(expires, time.Now().Add(dataTime)))
			var raw bytes.Buffer
			for {
				b, e := line(reader, 1001)
				if e != nil {
					_ = send("554 Invalid message data line")
					return
				}
				if bytes.Equal(b, []byte(".")) {
					break
				}
				if len(b) > 0 && b[0] == '.' {
					b = b[1:]
				}
				if len(b)+2 > 1000 {
					_ = send("554 Message data line too long")
					return
				}
				if raw.Len()+len(b)+2 > s.maxBytes {
					_ = send("552 Message too large")
					return
				}
				raw.Write(b)
				raw.WriteString("\r\n")
			}
			err = s.receive(sender, recipients, raw.Bytes())
			reset()
			switch {
			case err == nil:
				if !send("250 Message queued") {
					return
				}
			case errors.Is(err, errInvalidMail):
				if !send("554 Invalid mail headers") {
					return
				}
			default:
				if !send("451 Could not queue message; try again later") {
					return
				}
			}
		case "RSET":
			reset()
			if !send("250 Reset") {
				return
			}
		case "NOOP":
			if !send("250 OK") {
				return
			}
		case "HELP":
			if !send("214 Direct local SMTP delivery only") {
				return
			}
		case "QUIT":
			_ = send("221 Bye")
			return
		default:
			if !send("502 Command not implemented") {
				return
			}
		}
	}
	_ = send("421 Session limit reached")
}

func smtpPath(arg, prefix string, allowNull bool) (address, opts string, ok bool) {
	if len(arg) < len(prefix) || !strings.EqualFold(arg[:len(prefix)], prefix) {
		return "", "", false
	}
	path := strings.TrimLeft(arg[len(prefix):], " ")
	if len(path) < 2 || path[0] != '<' {
		return "", "", false
	}
	end := strings.IndexByte(path, '>')
	if end < 1 {
		return "", "", false
	}
	address, opts = path[1:end], path[end+1:]
	if opts != "" && opts[0] != ' ' {
		return "", "", false
	}
	opts = strings.TrimSpace(opts)
	return address, opts, (address == "" && allowNull) || mailbox(address)
}

func mailbox(address string) bool {
	if len(address) < 3 || len(address) > 254 || strings.ContainsAny(address, " <>\"\\") {
		return false
	}
	for _, b := range []byte(address) {
		if b < 33 || b >= 127 {
			return false
		}
	}
	p, err := mail.ParseAddress(address)
	return err == nil && p.Name == "" && p.Address == address
}

func contains(items []string, value string) bool {
	for _, v := range items {
		if v == value {
			return true
		}
	}
	return false
}
func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
