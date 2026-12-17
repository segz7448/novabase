// Package mailhooks receives direct SMTP mail for an explicit allowlist of
// addresses and dispatches durable, at-least-once NovaFunction jobs.
package mailhooks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/mail"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/functions"
	"github.com/segz7448/novabase/plugins/queues"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/types"
)

const (
	queue           = "__nb_internal.mailhooks"
	maxAcceptRoutes = 64
	retention       = 7 * 24 * time.Hour
)

var mailHost = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)+$`)
var functionName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// Config is disabled unless Listen is set. Routes are exact and case-folded.
type Config struct {
	Listen     string
	Hostname   string
	CertFile   string
	KeyFile    string
	RequireTLS bool
	MaxBytes   int
	MaxJobs    int
	Routes     []Route
}

type Route struct {
	Recipient string `json:"recipient"`
	Function  string `json:"function"`
}

// ConfigFromEnvironment reads mail-specific server configuration.
func ConfigFromEnvironment(getenv func(string) string) (Config, error) {
	c := Config{Listen: strings.TrimSpace(getenv("NOVABASE_MAIL_LISTEN"))}
	if c.Listen == "" {
		return c, nil
	}
	c.Hostname = strings.TrimSpace(getenv("NOVABASE_MAIL_HOSTNAME"))
	c.CertFile = getenv("NOVABASE_MAIL_CERT")
	c.KeyFile = getenv("NOVABASE_MAIL_KEY")
	if raw := strings.TrimSpace(getenv("NOVABASE_MAIL_REQUIRE_TLS")); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return Config{}, errors.New("NOVABASE_MAIL_REQUIRE_TLS must be true or false")
		}
		c.RequireTLS = v
	}
	for env, target := range map[string]*int{"NOVABASE_MAIL_MAX_BYTES": &c.MaxBytes, "NOVABASE_MAIL_MAX_JOBS": &c.MaxJobs} {
		if raw := strings.TrimSpace(getenv(env)); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 {
				return Config{}, fmt.Errorf("%s must be a positive integer", env)
			}
			*target = v
		}
	}
	raw := getenv("NOVABASE_MAIL_ROUTES")
	if len(raw) > 32<<10 {
		return Config{}, errors.New("NOVABASE_MAIL_ROUTES is too large")
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c.Routes); err != nil {
		return Config{}, fmt.Errorf("NOVABASE_MAIL_ROUTES: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return Config{}, errors.New("NOVABASE_MAIL_ROUTES has trailing data")
	}
	return c, nil
}

type service struct {
	app    core.App
	cfg    Config
	routes map[string]string
	mu     sync.Mutex
	smtp   *smtpServer
}

type delivery struct {
	ID         string `json:"id"`
	From       string `json:"from"`
	To         string `json:"to"`
	Function   string `json:"function"`
	ReceivedAt string `json:"receivedAt"`
	Raw        []byte `json:"raw"`
}

// Register sets up an optional SMTP receiver. Register the queues and functions
// plugins first. Mail is accepted only after its jobs commit to SQLite.
func Register(app core.App, c Config) error {
	if c.Listen == "" {
		app.OnServe().BindFunc(func(e *core.ServeEvent) error {
			e.Router.GET("/api/novabase/mail-hooks/status", func(req *core.RequestEvent) error {
				return req.JSON(200, map[string]any{"enabled": false})
			}).Bind(apis.RequireSuperuserAuth())
			return e.Next()
		})
		return nil
	}
	if !mailHost.MatchString(c.Hostname) || len(c.Hostname) > 253 || net.ParseIP(c.Hostname) != nil {
		return errors.New("Mail Hooks require a fully qualified SMTP hostname")
	}
	if len(c.Routes) == 0 || len(c.Routes) > maxAcceptRoutes {
		return errors.New("configure 1 to 64 Mail Hooks routes")
	}
	if c.MaxBytes == 0 {
		c.MaxBytes = 256 << 10
	}
	if c.MaxJobs == 0 {
		c.MaxJobs = 1000
	}
	if c.MaxBytes < 1024 || c.MaxBytes > 512<<10 || c.MaxJobs < 8 || c.MaxJobs > 10000 || int64(c.MaxBytes)*int64(c.MaxJobs) > 512<<20 {
		return errors.New("invalid Mail Hooks message or storage limit")
	}
	c.Routes = append([]Route(nil), c.Routes...)
	routes := make(map[string]string, len(c.Routes))
	for _, v := range c.Routes {
		address := strings.ToLower(v.Recipient)
		if !mailbox(address) || !functionName.MatchString(v.Function) || routes[address] != "" {
			return errors.New("invalid or duplicate Mail Hooks recipient/function mapping")
		}
		routes[address] = v.Function
	}
	var tlsConf *tls.Config
	if c.CertFile != "" || c.KeyFile != "" || c.RequireTLS {
		pair, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
		if err != nil {
			return fmt.Errorf("Mail Hooks STARTTLS: %w", err)
		}
		if err := pair.Leaf.VerifyHostname(c.Hostname); err != nil {
			return fmt.Errorf("Mail Hooks certificate does not cover %s", c.Hostname)
		}
		tlsConf = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}
	}
	p := &service{app: app, cfg: c, routes: routes}
	if err := queues.RegisterInternal(app, queues.InternalQueue{Name: queue, Timeout: 45 * time.Second, Handler: p.dispatch}); err != nil {
		return err
	}

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		l, err := net.Listen("tcp", c.Listen)
		if err != nil {
			return fmt.Errorf("Mail Hooks SMTP listen: %w", err)
		}
		s := &smtpServer{listener: l, name: c.Hostname, routes: routes, tlsConfig: tlsConf, requireTLS: c.RequireTLS, maxBytes: c.MaxBytes,
			receive: p.accept, connections: map[net.Conn]struct{}{}, peers: map[netip.Addr]int{}}
		e.Router.GET("/api/novabase/mail-hooks/status", p.status).Bind(apis.RequireSuperuserAuth())
		if err := e.Next(); err != nil {
			_ = l.Close()
			return err
		}
		p.mu.Lock()
		p.smtp = s
		p.mu.Unlock()
		app.Logger().Info("Mail Hooks SMTP listening", "address", l.Addr().String(), "routes", len(routes))
		go func() {
			if err := s.run(); err != nil && !errors.Is(err, net.ErrClosed) {
				app.Logger().Error("Mail Hooks SMTP stopped", "error", err.Error())
			}
			s.close()
			p.mu.Lock()
			if p.smtp == s {
				p.smtp = nil
			}
			p.mu.Unlock()
		}()
		return nil
	})
	app.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{Priority: -9000, Func: func(e *core.TerminateEvent) error {
		p.mu.Lock()
		s := p.smtp
		p.smtp = nil
		p.mu.Unlock()
		if s != nil {
			s.close()
		}
		return e.Next()
	}})
	app.Cron().MustAdd("__nbMailHooksCleanup__", "23 * * * *", func() {
		_, err := app.DB().NewQuery(`DELETE FROM _nb_jobs WHERE queue={:q} AND status IN ('done','dead') AND updated < {:cut}`).
			Bind(dbx.Params{"q": queue, "cut": types.NowDateTime().Add(-retention).String()}).Execute()
		if err != nil {
			app.Logger().Error("Mail Hooks cleanup failed")
		}
	})
	return nil
}

func (p *service) accept(from string, recipients []string, raw []byte) error {
	if i := bytes.Index(raw, []byte("\r\n\r\n")); i < 0 || i > 64<<10 {
		// A leading blank line is the separator for an empty header block.
		if !bytes.HasPrefix(raw, []byte("\r\n")) {
			return errInvalidMail
		}
	}
	if _, err := mail.ReadMessage(bytes.NewReader(raw)); err != nil {
		return errInvalidMail
	}
	return p.app.RunInTransaction(func(tx core.App) error {
		var count int
		if err := tx.DB().NewQuery(`SELECT COUNT(*) FROM _nb_jobs WHERE queue={:q}`).Bind(dbx.Params{"q": queue}).Row(&count); err != nil {
			return err
		}
		received := time.Now().UTC().Format(time.RFC3339Nano)
		for _, recipient := range recipients {
			fn := p.routes[recipient]
			if fn == "" {
				return errInvalidMail
			}
			sum := sha256.New()
			sum.Write([]byte(from))
			sum.Write([]byte{0})
			sum.Write([]byte(recipient))
			sum.Write([]byte{0})
			sum.Write(raw)
			id := hex.EncodeToString(sum.Sum(nil))
			var exists int
			if err := tx.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM _nb_jobs WHERE queue={:q} AND dedupe_key={:id})`).Bind(dbx.Params{"q": queue, "id": id}).Row(&exists); err != nil {
				return err
			}
			if exists != 0 {
				continue
			}
			if count >= p.cfg.MaxJobs {
				return errors.New("Mail Hooks storage limit reached")
			}
			if _, err := queues.EnqueueInternal(tx, queue, delivery{ID: id, From: from, To: recipient, Function: fn, ReceivedAt: received, Raw: raw}, queues.Options{DedupeKey: id, MaxAttempts: 8}); err != nil {
				return err
			}
			count++
		}
		return nil
	})
}

func (p *service) dispatch(ctx context.Context, job *core.Record) (any, error) {
	var d delivery
	if err := json.Unmarshal([]byte(job.GetString("payload")), &d); err != nil {
		return nil, errors.New("invalid mail job payload")
	}
	if p.routes[d.To] != d.Function || d.Function == "" {
		return nil, errors.New("mail address or target function no longer assigned")
	}
	if _, err := functions.InvokeCheckedWithContext(ctx, p.app, d.Function, messagePayload(d, job.GetInt("attempts"))); err != nil {
		// Function errors can contain mail or secrets. Do not retain them in
		// the queue's status or leak them to a remote SMTP sender.
		return nil, errors.New("mail function failed")
	}
	return map[string]any{"deliveryId": d.ID}, nil
}

func (p *service) status(e *core.RequestEvent) error {
	type row struct {
		Status string `db:"status"`
		N      int    `db:"n"`
	}
	var rows []row
	if err := p.app.DB().NewQuery(`SELECT status, COUNT(*) AS n FROM _nb_jobs WHERE queue={:q} GROUP BY status`).Bind(dbx.Params{"q": queue}).All(&rows); err != nil {
		return e.InternalServerError("Could not read Mail Hooks status", err)
	}
	counts := map[string]int{"pending": 0, "running": 0, "done": 0, "dead": 0}
	for _, r := range rows {
		counts[r.Status] = r.N
	}
	p.mu.Lock()
	address := ""
	if p.smtp != nil {
		address = p.smtp.listener.Addr().String()
	}
	p.mu.Unlock()
	return e.JSON(200, map[string]any{"enabled": true, "listen": address, "routes": p.cfg.Routes, "jobs": counts, "maxBytes": p.cfg.MaxBytes, "maxJobs": p.cfg.MaxJobs, "startTLS": p.cfg.CertFile != "", "requireTLS": p.cfg.RequireTLS})
}
