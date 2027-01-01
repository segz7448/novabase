// Package pgwire lets PostgreSQL clients read the NovaBase database.
//
// It speaks the PostgreSQL wire protocol (version 3) but runs SQLite: the SQL
// dialect, types and catalogs are SQLite's. It is off unless an address is
// configured, accepts superuser logins only and opens the database read-only.
package pgwire

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/segz7448/novabase/core"
	"golang.org/x/crypto/bcrypt"
)

const (
	maxConnections = 16
	maxMessage     = 1 << 20
	maxRows        = 10_000
	maxResultBytes = 16 << 20
	maxPrepared    = 64
	loginTimeout   = 10 * time.Second
	idleTimeout    = 30 * time.Minute
	txIdleTimeout  = time.Minute // an open snapshot holds back WAL cleanup
	maxFailures    = 5
	failureWindow  = time.Minute

	sslRequest    = 80877103
	gssRequest    = 80877104
	cancelRequest = 80877102
)

// Config is read once when the server starts. An empty Address disables it.
type Config struct {
	Address string
	// CertFile and KeyFile enable TLS. They are required unless Address is
	// loopback, because the password crosses this connection.
	CertFile, KeyFile string
	// StatementTimeout defaults to 30s.
	StatementTimeout time.Duration
}

type server struct {
	app  core.App
	cfg  Config
	tls  *tls.Config
	ln   net.Listener
	stop context.CancelFunc
	ctx  context.Context
	wg   sync.WaitGroup

	mu       sync.Mutex
	conns    map[net.Conn]struct{}
	cancels  map[uint64]func()
	failures map[string][]time.Time
	nextPID  uint32
}

// Register starts the listener with the application server when configured.
func Register(app core.App, cfg Config) error {
	if cfg.Address == "" {
		return nil
	}
	host, _, err := net.SplitHostPort(cfg.Address)
	if err != nil {
		return fmt.Errorf("pgwire address: %w", err)
	}
	ip, ipErr := netip.ParseAddr(host)
	loopback := host == "localhost" || ipErr == nil && ip.IsLoopback()
	if (cfg.CertFile == "") != (cfg.KeyFile == "") {
		return errors.New("pgwire needs both a TLS certificate and key")
	}
	if !loopback && cfg.CertFile == "" {
		return errors.New("pgwire needs TLS to listen beyond this machine")
	}
	var tlsConfig *tls.Config
	if cfg.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
		if err != nil {
			return fmt.Errorf("pgwire TLS: %w", err)
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	if cfg.StatementTimeout <= 0 {
		cfg.StatementTimeout = 30 * time.Second
	}
	var current *server
	var mu sync.Mutex
	closeCurrent := func() {
		mu.Lock()
		defer mu.Unlock()
		if current != nil {
			current.close()
			current = nil
		}
	}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		closeCurrent()
		s, err := listen(e.App, cfg, tlsConfig)
		if err != nil {
			return err
		}
		mu.Lock()
		current = s
		mu.Unlock()
		e.App.Logger().Info("pgwire: listening", "address", s.ln.Addr().String())
		return e.Next()
	})
	app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error {
		closeCurrent()
		return e.Next()
	})
	return nil
}

func listen(app core.App, cfg Config, tlsConfig *tls.Config) (*server, error) {
	ln, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		return nil, fmt.Errorf("pgwire: %w", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	s := &server{app: app, cfg: cfg, tls: tlsConfig, ln: ln, ctx: ctx, stop: stop,
		conns: map[net.Conn]struct{}{}, cancels: map[uint64]func(){}, failures: map[string][]time.Time{}}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

func (s *server) close() {
	s.stop()
	_ = s.ln.Close()
	s.mu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *server) accept() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			if s.ctx.Err() != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		s.mu.Lock()
		// a cancel request needs a connection of its own
		full := len(s.conns) >= maxConnections+2
		if !full && s.ctx.Err() == nil {
			s.conns[c] = struct{}{}
			s.wg.Add(1)
			go s.serve(c)
		} else {
			_ = c.Close()
		}
		s.mu.Unlock()
	}
}

func (s *server) serve(raw net.Conn) {
	defer s.wg.Done()
	conn := raw
	defer func() {
		if p := recover(); p != nil {
			s.app.Logger().Error("pgwire: connection failed", "panic", fmt.Sprint(p))
		}
		_ = conn.Close()
		s.mu.Lock()
		delete(s.conns, raw)
		s.mu.Unlock()
	}()
	_ = raw.SetDeadline(time.Now().Add(loginTimeout))

	var params map[string]string
	secured := false
	for params == nil {
		body, err := readBody(conn, 10_000)
		if err != nil || len(body) < 4 {
			return
		}
		switch code := binary.BigEndian.Uint32(body); {
		case code == sslRequest && !secured && s.tls != nil:
			if _, err := conn.Write([]byte{'S'}); err != nil {
				return
			}
			secure := tls.Server(conn, s.tls)
			if err := secure.HandshakeContext(s.ctx); err != nil {
				return
			}
			conn, secured = secure, true
		case code == sslRequest || code == gssRequest:
			if _, err := conn.Write([]byte{'N'}); err != nil {
				return
			}
		case code == cancelRequest:
			if len(body) == 12 {
				s.cancel(binary.BigEndian.Uint64(body[4:]))
			}
			return
		case code>>16 == 3:
			params = map[string]string{}
			r := &reader{b: body[4:]}
			var unknown []string
			for !r.bad && len(r.b) > 1 {
				k, v := r.str(), r.str()
				params[k] = v
				if strings.HasPrefix(k, "_pq_.") {
					unknown = append(unknown, k)
				}
			}
			if r.bad {
				return
			}
			if code&0xffff != 0 || len(unknown) > 0 {
				w := bufio.NewWriter(conn)
				m := newMessage('v').int32(0).int32(len(unknown))
				for _, k := range unknown {
					m.str(k)
				}
				m.send(w)
				if w.Flush() != nil {
					return
				}
			}
		default:
			return
		}
	}

	w := bufio.NewWriter(conn)
	br := bufio.NewReader(conn)
	fatal := func(code, text string) {
		sendError(w, "FATAL", code, text)
		_ = w.Flush()
	}
	if s.tls != nil && !secured {
		fatal("28000", "this server requires TLS (sslmode=require)")
		return
	}
	newMessage('R').int32(3).send(w) // cleartext password
	if w.Flush() != nil {
		return
	}
	kind, err := br.ReadByte()
	if err != nil || kind != 'p' {
		return
	}
	body, err := readBody(br, 1024)
	if err != nil {
		return
	}
	password := strings.TrimSuffix(string(body), "\x00")

	remote := raw.RemoteAddr().String()
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	admin, err := s.login(remote, params["user"], password)
	if err != nil {
		s.app.Logger().Warn("pgwire: login refused", "ip", remote, "reason", err.Error())
		fatal("28P01", "login failed")
		return
	}

	s.mu.Lock()
	active := len(s.cancels)
	s.mu.Unlock()
	if active >= maxConnections {
		fatal("53300", "too many connections")
		return
	}
	sess, err := s.newSession(admin, w)
	if err != nil {
		s.app.Logger().Error("pgwire: cannot open the database", "error", err)
		fatal("58000", "cannot open the database")
		return
	}
	defer sess.close()

	var secret [4]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return
	}
	s.mu.Lock()
	s.nextPID++
	pid := s.nextPID
	key := uint64(pid)<<32 | uint64(binary.BigEndian.Uint32(secret[:]))
	s.cancels[key] = sess.interrupt
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.cancels, key)
		s.mu.Unlock()
	}()

	newMessage('R').int32(0).send(w)
	for _, p := range [][2]string{
		{"server_version", "16.0 (NovaBase SQLite)"}, {"server_encoding", "UTF8"}, {"client_encoding", "UTF8"},
		{"DateStyle", "ISO, MDY"}, {"integer_datetimes", "on"}, {"standard_conforming_strings", "on"},
		{"default_transaction_read_only", "on"},
	} {
		newMessage('S').str(p[0]).str(p[1]).send(w)
	}
	newMessage('K').int32(int(pid)).bytes(secret[:]).send(w)
	sess.ready()
	_ = raw.SetWriteDeadline(time.Time{})

	for {
		if w.Buffered() > 0 && br.Buffered() == 0 {
			_ = raw.SetWriteDeadline(time.Now().Add(s.cfg.StatementTimeout))
			if w.Flush() != nil {
				return
			}
		}
		idle := idleTimeout
		if sess.tx != 'I' {
			idle = txIdleTimeout
		}
		_ = raw.SetReadDeadline(time.Now().Add(idle))
		kind, err := br.ReadByte()
		if err != nil {
			return
		}
		body, err := readBody(br, maxMessage)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				fatal("08P01", "message refused")
			}
			return
		}
		if kind == 'X' {
			return
		}
		// large results flush on their own while being written
		_ = raw.SetWriteDeadline(time.Now().Add(idleTimeout))
		if !sess.handle(kind, body) {
			_ = w.Flush()
			return
		}
	}
}

func (s *server) cancel(key uint64) {
	s.mu.Lock()
	fn := s.cancels[key]
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// login applies the same gates as a superuser password sign in. A collection
// that requires a second factor is refused: this protocol cannot ask for one.
func (s *server) login(ip, email, password string) (*core.Record, error) {
	s.mu.Lock()
	recent := s.failures[ip][:0]
	for _, t := range s.failures[ip] {
		if time.Since(t) < failureWindow {
			recent = append(recent, t)
		}
	}
	// Counted before the password check so parallel guesses share one budget.
	if len(recent) >= maxFailures {
		s.failures[ip] = recent
		s.mu.Unlock()
		return nil, errors.New("too many failed attempts")
	}
	if len(s.failures) > 4096 { // bounded memory under many source addresses
		clear(s.failures)
	}
	s.failures[ip] = append(recent, time.Now())
	s.mu.Unlock()

	if allowed := s.app.Settings().SuperuserIPs; len(allowed) > 0 && !ipAllowed(allowed, ip) {
		return nil, errors.New("address not allowed for superusers")
	}
	col, err := s.app.FindCachedCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		return nil, err
	}
	if !col.PasswordAuth.Enabled {
		return nil, errors.New("password sign in is turned off")
	}
	if col.MFA.Enabled {
		return nil, errors.New("superusers require a second factor")
	}
	record, err := s.app.FindAuthRecordByEmail(col, email)
	if err != nil {
		// spend the same time as a real check, so emails cannot be probed
		_ = bcrypt.CompareHashAndPassword(decoyHash(), []byte(password))
		return nil, errors.New("wrong email or password")
	}
	if !record.ValidatePassword(password) {
		return nil, errors.New("wrong email or password")
	}
	s.mu.Lock()
	delete(s.failures, ip)
	s.mu.Unlock()
	return record, nil
}

var decoyHash = sync.OnceValue(func() []byte {
	h, _ := bcrypt.GenerateFromPassword([]byte("no such account"), bcrypt.DefaultCost)
	return h
})

func ipAllowed(list []string, ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, entry := range list {
		if p, err := netip.ParsePrefix(entry); err == nil {
			if p.Contains(addr) {
				return true
			}
		} else if a, err := netip.ParseAddr(entry); err == nil && a.Unmap() == addr {
			return true
		}
	}
	return false
}
