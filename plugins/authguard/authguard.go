// Package authguard throttles login attempts per client IP, with no captcha.
//
// Failed auth-with-password / auth-with-otp / OAuth2 attempts are counted per
// IP in a sliding window. Once an IP reaches MaxFailures inside Window, further
// attempts get 429 with a Retry-After header. The lockout doubles on each
// repeat (up to MaxLockout) and a successful login clears the counter.
// Password-reset, verification and OTP-request endpoints are rate limited too,
// since they send email.
//
// State is kept in memory, so it costs nothing and resets on restart.
// Superusers can see current lockouts at GET /api/novabase/authguard and clear
// one with DELETE /api/novabase/authguard/{ip}.
package authguard

import (
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/router"
)

// Config tunes the guard. Zero values pick defaults.
type Config struct {
	Disabled    bool
	MaxFailures int           // failed logins per IP inside Window before lockout (default 8)
	Window      time.Duration // sliding window (default 10m)
	Lockout     time.Duration // first lockout (default 1m); doubles on repeat
	MaxLockout  time.Duration // cap (default 1h)
	MailMax     int           // email-sending requests per IP inside Window (default 10)

	// Late, when set, runs at serve time so command line flags are already parsed.
	Late func(*Config)
}

type entry struct {
	fails      []time.Time
	mails      []time.Time
	lockedTill time.Time
	strikes    int
	lastSeen   time.Time
}

type guard struct {
	cfg   Config
	mu    sync.Mutex
	ips   map[string]*entry
	now   func() time.Time
	off   bool
	quiet *core.QuietProfile
}

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App, cfg Config) {
	if err := Register(app, cfg); err != nil {
		panic(err)
	}
}

// Register registers the plugin.
func Register(app core.App, cfg Config) error {
	g := &guard{ips: map[string]*entry{}, now: time.Now}
	app.OnServe().Bind(&hook.Handler[*core.ServeEvent]{
		Id:       "novabaseAuthGuardInit",
		Priority: -9999,
		Func: func(e *core.ServeEvent) error {
			c := cfg
			if c.Late != nil {
				c.Late(&c)
			}
			g.cfg = withDefaults(c)
			g.off = g.cfg.Disabled
			return e.Next()
		},
	})
	g.cfg = withDefaults(cfg)
	return g.register(app)
}

func withDefaults(cfg Config) Config {
	if cfg.MaxFailures <= 0 {
		cfg.MaxFailures = 8
	}
	if cfg.Window <= 0 {
		cfg.Window = 10 * time.Minute
	}
	if cfg.Lockout <= 0 {
		cfg.Lockout = time.Minute
	}
	if cfg.MaxLockout <= 0 {
		cfg.MaxLockout = time.Hour
	}
	if cfg.MailMax <= 0 {
		cfg.MailMax = 10
	}
	return cfg
}

func (g *guard) register(app core.App) error {

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.Bind(&hook.Handler[*core.RequestEvent]{
			Id:       "novabaseAuthGuard",
			Priority: -1100,
			Func:     g.middleware,
		})
		e.Router.GET("/api/novabase/authguard", g.list).Bind(apis.RequireSuperuserAuth())
		e.Router.DELETE("/api/novabase/authguard/{ip}", g.clear).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})

	g.quiet = core.Quiet(app)
	if g.quiet == nil {
		go func() {
			t := time.NewTicker(time.Minute)
			defer t.Stop()
			for range t.C {
				g.sweep()
			}
		}()
	}
	return nil
}

func kind(r *http.Request) string {
	if r.Method != http.MethodPost {
		return ""
	}
	p := r.URL.Path
	if strings.HasPrefix(p, "/api/novabase/passkeys/") {
		if strings.HasSuffix(p, "/login/finish") {
			return "login"
		}
		if strings.HasSuffix(p, "/login/begin") {
			return "login-start"
		}
	}
	if !strings.HasPrefix(p, "/api/collections/") {
		return ""
	}
	switch {
	case strings.HasSuffix(p, "/auth-with-password"), strings.HasSuffix(p, "/auth-with-otp"), strings.HasSuffix(p, "/auth-with-oauth2"):
		return "login"
	case strings.HasSuffix(p, "/request-password-reset"), strings.HasSuffix(p, "/request-verification"),
		strings.HasSuffix(p, "/request-otp"), strings.HasSuffix(p, "/request-email-change"):
		return "mail"
	}
	return ""
}

func (g *guard) middleware(e *core.RequestEvent) error {
	k := kind(e.Request)
	if k == "" || g.off {
		return e.Next()
	}
	ip := e.RealIP()
	now := g.now()

	g.mu.Lock()
	en := g.ips[ip]
	if en == nil {
		en = &entry{}
		g.ips[ip] = en
	}
	en.lastSeen = now
	g.scheduleSweep(now.Add(g.cfg.Window * 2))
	if now.Before(en.lockedTill) {
		wait := en.lockedTill.Sub(now)
		g.mu.Unlock()
		return tooMany(e, wait)
	}
	if k == "mail" {
		en.mails = prune(en.mails, now, g.cfg.Window)
		if len(en.mails) >= g.cfg.MailMax {
			wait := en.mails[0].Add(g.cfg.Window).Sub(now)
			g.mu.Unlock()
			return tooMany(e, wait)
		}
		en.mails = append(en.mails, now)
		g.mu.Unlock()
		return e.Next()
	}
	g.mu.Unlock()
	if k == "login-start" {
		return e.Next()
	}

	err := e.Next()

	failed := err != nil
	if errors.Is(err, apis.ErrMFA) {
		failed = false
	}
	if failed {
		var ae *router.ApiError
		if errors.As(err, &ae) && (ae.Status >= 500 || ae.Status == http.StatusTooManyRequests) {
			failed = false
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if failed {
		en.fails = prune(append(en.fails, now), now, g.cfg.Window)
		if len(en.fails) >= g.cfg.MaxFailures {
			d := g.cfg.Lockout << uint(min(en.strikes, 20))
			if d > g.cfg.MaxLockout || d <= 0 {
				d = g.cfg.MaxLockout
			}
			en.lockedTill = now.Add(d)
			en.strikes++
			en.fails = nil
		}
	} else if err == nil {
		en.fails = nil
		en.strikes = 0
	}
	return err
}

func tooMany(e *core.RequestEvent, wait time.Duration) error {
	secs := int(wait.Seconds()) + 1
	e.Response.Header().Set("Retry-After", strconv.Itoa(secs))
	return e.TooManyRequestsError("Too many attempts from this address. Try again in "+strconv.Itoa(secs)+" seconds.", nil)
}

func prune(ts []time.Time, now time.Time, window time.Duration) []time.Time {
	i := 0
	for i < len(ts) && now.Sub(ts[i]) > window {
		i++
	}
	return ts[i:]
}

func (g *guard) sweep() {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	var next time.Time
	for ip, en := range g.ips {
		expires := en.lastSeen.Add(g.cfg.Window * 2)
		if en.lockedTill.After(expires) {
			expires = en.lockedTill
		}
		if !expires.After(now) {
			delete(g.ips, ip)
			continue
		}
		if next.IsZero() || expires.Before(next) {
			next = expires
		}
	}
	if !next.IsZero() {
		g.scheduleSweep(next)
	}
}

func (g *guard) scheduleSweep(at time.Time) {
	if g.quiet != nil {
		g.quiet.Scheduler.Request("authguard.sweep", at, g.sweep)
	}
}

func (g *guard) list(e *core.RequestEvent) error {
	now := g.now()
	g.mu.Lock()
	out := []map[string]any{}
	for ip, en := range g.ips {
		locked := now.Before(en.lockedTill)
		if !locked && len(prune(en.fails, now, g.cfg.Window)) == 0 {
			continue
		}
		row := map[string]any{
			"ip":       ip,
			"failures": len(prune(en.fails, now, g.cfg.Window)),
			"strikes":  en.strikes,
			"locked":   locked,
		}
		if locked {
			row["retryAfter"] = int(en.lockedTill.Sub(now).Seconds()) + 1
		}
		out = append(out, row)
	}
	g.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i]["ip"].(string) < out[j]["ip"].(string) })
	return e.JSON(http.StatusOK, map[string]any{
		"maxFailures": g.cfg.MaxFailures,
		"windowSec":   int(g.cfg.Window.Seconds()),
		"entries":     out,
	})
}

func (g *guard) clear(e *core.RequestEvent) error {
	ip := e.Request.PathValue("ip")
	g.mu.Lock()
	_, ok := g.ips[ip]
	delete(g.ips, ip)
	g.mu.Unlock()
	if !ok {
		return e.NotFoundError("", nil)
	}
	return e.NoContent(http.StatusNoContent)
}
