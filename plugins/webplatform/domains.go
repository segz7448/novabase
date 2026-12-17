package webplatform

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"golang.org/x/net/idna"
	"golang.org/x/sync/singleflight"
)

const domainTTL = 24 * time.Hour
const maxDomains = 192
const maxSiteDomains = 12
const verificationPrefix = "novabase-verification="
const validationTimeout = 6 * time.Second
const domainSelect = `SELECT host,site,token,tls_mode,alias_to,verified_until,checked_at,removed,note FROM _nb_web_domain`

var errDomainClaim = errors.New("hostname is already attached; detach it first")
var errDomainBusy = errors.New("domain changed during verification; reopen it and retry")
var errDomainLimit = errors.New("domain limit reached")
var errDomainAlias = errors.New("alias target must be another direct hostname on this site")

type domain struct {
	Host          string `db:"host" json:"host"`
	Site          string `db:"site" json:"site"`
	Token         string `db:"token" json:"-"`
	TLSMode       string `db:"tls_mode" json:"tlsMode"`
	AliasTo       string `db:"alias_to" json:"aliasTo"`
	VerifiedUntil int64  `db:"verified_until" json:"verifiedUntil"`
	CheckedAt     int64  `db:"checked_at" json:"checkedAt"`
	Removed       bool   `db:"removed" json:"-"`
	Note          string `db:"note" json:"note,omitempty"`
}

func (d domain) verified(now time.Time) bool { return !d.Removed && d.VerifiedUntil > now.Unix() }

type dnsResolver interface {
	LookupTXT(context.Context, string) ([]string, error)
	LookupCNAME(context.Context, string) (string, error)
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}

type domainConfig struct {
	target        string
	addresses     []netip.Addr
	acmeDirectory string
	acmeClient    *http.Client
	certDir       string
}

func readDomainConfig(get func(string) string) (domainConfig, error) {
	var c domainConfig
	if raw := strings.TrimSpace(get("NOVABASE_DOMAIN_TARGET")); raw != "" {
		host, err := domainHost(raw)
		if err != nil {
			return c, fmt.Errorf("NOVABASE_DOMAIN_TARGET: %w", err)
		}
		c.target = host
	}
	seen := map[netip.Addr]bool{}
	for _, raw := range strings.Split(get("NOVABASE_DOMAIN_IPS"), ",") {
		addr := strings.TrimSpace(raw)
		if addr == "" {
			continue
		}
		ip, err := netip.ParseAddr(addr)
		if err != nil || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() {
			return c, errors.New("NOVABASE_DOMAIN_IPS must contain IP addresses of your ingress")
		}
		ip = ip.Unmap()
		if !seen[ip] {
			c.addresses = append(c.addresses, ip)
			seen[ip] = true
		}
		if len(c.addresses) > 16 {
			return c, errors.New("maximum 16 NOVABASE_DOMAIN_IPS addresses")
		}
	}
	if raw := strings.TrimSpace(get("NOVABASE_DOMAIN_ACME_DIRECTORY")); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return c, errors.New("NOVABASE_DOMAIN_ACME_DIRECTORY must be the HTTPS URL of your selected ACME CA directory")
		}
		if get("NOVABASE_DOMAIN_ACME_ACCEPT_TOS") != "1" {
			return c, errors.New("set NOVABASE_DOMAIN_ACME_ACCEPT_TOS=1 only after accepting your selected ACME CA terms")
		}
		c.acmeDirectory = u.String()
	}
	if raw := strings.TrimSpace(get("NOVABASE_DOMAIN_CERT_DIR")); raw != "" {
		if !filepath.IsAbs(raw) {
			return c, errors.New("NOVABASE_DOMAIN_CERT_DIR must be an absolute protected directory")
		}
		info, err := os.Stat(raw)
		if err != nil || !info.IsDir() {
			return c, errors.New("NOVABASE_DOMAIN_CERT_DIR must exist and be a directory")
		}
		c.certDir = filepath.Clean(raw)
	}
	return c, nil
}

func (c domainConfig) validateCertDirectory(dataDir string) error {
	if c.certDir == "" {
		return nil
	}
	dataDir, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return err
	}
	certDir, err := filepath.EvalSymlinks(c.certDir)
	if err != nil {
		return err
	}
	dataDir, err = filepath.Abs(dataDir)
	if err != nil {
		return err
	}
	certDir, err = filepath.Abs(certDir)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(dataDir, certDir)
	if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		return errors.New("keep NOVABASE_DOMAIN_CERT_DIR outside the NovaBase data directory so backups cannot include those private keys")
	}
	return nil
}

func (c domainConfig) enabled() bool { return c.target != "" || len(c.addresses) > 0 }

func domainHost(s string) (string, error) {
	errHost := errors.New("enter an exact DNS hostname, with no scheme, port, path or wildcard")
	if s != strings.TrimSpace(s) || len(s) > 1024 || strings.ContainsAny(s, "/@:%*[]\\?# \r\n\t") {
		return "", errHost
	}
	s = strings.TrimSuffix(s, ".")
	ascii, err := idna.Lookup.ToASCII(s)
	ascii = strings.ToLower(ascii)
	if err != nil || len(ascii) > 240 || !strings.Contains(ascii, ".") || net.ParseIP(ascii) != nil {
		return "", errHost
	}
	for _, part := range strings.Split(ascii, ".") {
		if len(part) < 1 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return "", errHost
		}
		for _, ch := range part {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
				return "", errHost
			}
		}
	}
	return ascii, nil
}

func authorityHost(raw string) (string, error) {
	if host, port, err := net.SplitHostPort(raw); err == nil && port != "" {
		raw = host
	}
	return domainHost(raw)
}

type domainService struct {
	cfg         domainConfig
	resolver    dnsResolver
	baseHost    string
	reserved    func(context.Context, string) error
	cap         chan struct{}
	importSlots chan struct{}
	writes      sync.Mutex
	checks      singleflight.Group
	mu          sync.RWMutex
	known       map[string]domain
	tlsCache    domainTLSCache
}

func domainsNew(cfg domainConfig, baseHost string, resolver dnsResolver) *domainService {
	return &domainService{cfg: cfg, baseHost: baseHost, resolver: resolver, cap: make(chan struct{}, 4), importSlots: make(chan struct{}, 4), known: map[string]domain{}}
}

func ensureDomains(app core.App) error {
	_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_web_domain (host TEXT PRIMARY KEY,site TEXT NOT NULL,token TEXT NOT NULL,tls_mode TEXT NOT NULL,alias_to TEXT NOT NULL DEFAULT '',verified_until INTEGER NOT NULL DEFAULT 0,checked_at INTEGER NOT NULL DEFAULT 0,removed INTEGER NOT NULL DEFAULT 0,note TEXT NOT NULL DEFAULT '') WITHOUT ROWID`).Execute()
	return err
}

func (d *domainService) reload(app core.App) error {
	var rows []domain
	if err := app.DB().NewQuery(domainSelect).All(&rows); err != nil {
		return err
	}
	snapshot := make(map[string]domain, len(rows))
	for _, row := range rows {
		snapshot[row.Host] = row
	}
	d.mu.Lock()
	d.known = snapshot
	d.mu.Unlock()
	return nil
}

func (d *domainService) find(host string) (domain, bool) {
	d.mu.RLock()
	p, ok := d.known[host]
	d.mu.RUnlock()
	return p, ok
}

func (d *domainService) live(p domain) bool { return d.cfg.enabled() && p.verified(time.Now()) }

func (d *domainService) verifyDNS(ctx context.Context, p domain) (string, bool) {
	txt, err := d.resolver.LookupTXT(ctx, "_novabase."+p.Host+".")
	if err != nil && !dnsMissing(err) {
		return "DNS lookup temporarily failed; retry after the resolver recovers", false
	}
	proof := verificationPrefix + p.Token
	owned := false
	for _, r := range txt {
		if subtle.ConstantTimeCompare([]byte(r), []byte(proof)) == 1 {
			owned = true
			break
		}
	}
	if !owned {
		return "The required ownership TXT record was not found", true
	}
	if d.cfg.target != "" {
		cname, err := d.resolver.LookupCNAME(ctx, p.Host+".")
		if target, e := domainHost(cname); err == nil && e == nil && target == d.cfg.target && target != p.Host {
			return "", true
		}
		if err != nil && !dnsMissing(err) && len(d.cfg.addresses) == 0 {
			return "CNAME lookup temporarily failed; retry later", false
		}
	}
	if len(d.cfg.addresses) > 0 {
		found, err := d.resolver.LookupNetIP(ctx, "ip", p.Host+".")
		if err != nil && !dnsMissing(err) {
			return "Address lookup temporarily failed; retry later", false
		}
		if len(found) > 0 {
			for _, ip := range found {
				accepted := false
				for _, want := range d.cfg.addresses {
					if ip.Unmap() == want {
						accepted = true
						break
					}
				}
				if !accepted {
					return "At least one A or AAAA record points somewhere other than the configured ingress", true
				}
			}
			return "", true
		}
	}
	return "Set the CNAME target or the configured A/AAAA records before verifying", true
}

func dnsMissing(err error) bool { var e *net.DNSError; return errors.As(err, &e) && e.IsNotFound }

func (d *domainService) verify(app core.App, p domain, ctx context.Context) (domain, error) {
	result, err, _ := d.checks.Do(p.Host+"\x00"+p.Token, func() (any, error) { return d.verifyOnce(app, p, ctx) })
	if err != nil {
		return domain{}, err
	}
	return result.(domain), nil
}

func (d *domainService) verifyOnce(app core.App, p domain, ctx context.Context) (domain, error) {
	existing, known := d.find(p.Host)
	if !known || existing.Removed || existing.Token != p.Token {
		return domain{}, errDomainBusy
	}
	p = existing
	ctx, cancel := context.WithTimeout(ctx, validationTimeout)
	defer cancel()
	note, definite := d.verifyDNS(ctx, p)
	until := p.VerifiedUntil
	checked := time.Now()
	if note == "" {
		until = checked.Add(domainTTL).Unix()
	} else if definite {
		until = 0
	}
	d.writes.Lock()
	defer d.writes.Unlock()
	newest, exists := d.find(p.Host)
	if !exists || newest.Removed || newest.Token != p.Token {
		return domain{}, errDomainBusy
	}
	updated, err := app.DB().NewQuery(`UPDATE _nb_web_domain SET verified_until={:until},checked_at={:checked},note={:note} WHERE host={:host} AND token={:token} AND removed=0`).Bind(dbx.Params{"until": until, "checked": checked.Unix(), "note": note, "host": p.Host, "token": p.Token}).Execute()
	if err != nil {
		return domain{}, err
	}
	n, err := updated.RowsAffected()
	if err != nil {
		return domain{}, err
	}
	if n != 1 {
		return domain{}, errDomainBusy
	}
	if err = d.reload(app); err != nil {
		return domain{}, err
	}
	p, _ = d.find(p.Host)
	return p, nil
}

func (d *domainService) registerCron(app core.App) {
	if !d.cfg.enabled() {
		return
	}
	app.Cron().MustAdd("__nbRecheckSiteDomains__", "*/30 * * * *", func() {
		d.mu.RLock()
		initial := make([]domain, 0, len(d.known))
		for _, p := range d.known {
			if !p.Removed && p.CheckedAt > 0 {
				initial = append(initial, p)
			}
		}
		d.mu.RUnlock()
		timer, cancel := context.WithTimeout(context.Background(), 7*time.Minute)
		defer cancel()
		var wg sync.WaitGroup
		for _, p := range initial {
			select {
			case d.cap <- struct{}{}:
			case <-timer.Done():
				wg.Wait()
				return
			}
			wg.Go(func() {
				defer func() { <-d.cap }()
				if _, err := d.verify(app, p, timer); err != nil && !errors.Is(err, errDomainBusy) {
					app.Logger().Warn("Domain DNS recheck failed", "host", p.Host, "error", err.Error())
				}
			})
		}
		wg.Wait()
	})
}

type domainView struct {
	domain
	DNS    map[string]any `json:"dns,omitempty"`
	Status string         `json:"status"`
	HTTPS  string         `json:"https"`
}

func (d *domainService) view(p domain) domainView {
	v := domainView{domain: p, Status: "pending"}
	if p.CheckedAt > 0 {
		v.Status = "needs_verification"
	}
	if d.live(p) {
		v.Status = "verified"
	}
	v.DNS = map[string]any{"txtName": "_novabase." + p.Host, "txtValue": verificationPrefix + p.Token, "cnameName": p.Host, "cnameTarget": d.cfg.target, "addresses": d.cfg.addresses}
	switch p.TLSMode {
	case "proxy":
		v.HTTPS = "TLS at your reverse proxy (not checked)"
	case "acme":
		v.HTTPS = "Certificate requested on a verified HTTPS handshake"
	case "imported":
		v.HTTPS = "Certificate from the operator's protected directory"
	}
	if item, ok := d.tlsCache.get(p); ok && item.issue != "" {
		v.HTTPS = item.issue
	}
	if d.tlsCache.ready(p) {
		v.HTTPS = "Certificate loaded for this hostname"
	}
	return v
}

func (d *domainService) list(app core.App, e *core.RequestEvent) error {
	name := e.Request.PathValue("site")
	if _, err := loadSite(app, name); err != nil {
		return badSQL(e, err)
	}
	var rows []domain
	if err := app.DB().NewQuery(domainSelect + ` WHERE site={:site} AND removed=0 ORDER BY host`).Bind(dbx.Params{"site": name}).All(&rows); err != nil {
		return err
	}
	out := make([]domainView, 0, len(rows))
	for _, p := range rows {
		out = append(out, d.view(p))
	}
	return e.JSON(200, map[string]any{"domains": out, "enabled": d.cfg.enabled(), "acme": d.cfg.acmeDirectory != "", "imported": d.cfg.certDir != ""})
}

func domainError(e *core.RequestEvent, err error) error {
	if errors.Is(err, errDomainClaim) || errors.Is(err, errDomainBusy) {
		return e.Error(409, err.Error(), nil)
	}
	if errors.Is(err, errDomainLimit) || errors.Is(err, errDomainAlias) {
		return e.BadRequestError(err.Error(), nil)
	}
	return badSQL(e, err)
}

func (d *domainService) claim(e *core.RequestEvent) error {
	if !d.cfg.enabled() {
		return e.Error(503, "Custom hostname routing needs a configured CNAME target or public address list", nil)
	}
	var f struct {
		Host    string `json:"host"`
		TLSMode string `json:"tlsMode"`
		AliasTo string `json:"aliasTo"`
	}
	if err := e.BindBody(&f); err != nil {
		return e.BadRequestError("Invalid hostname request", nil)
	}
	host, err := domainHost(f.Host)
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	if host == d.baseHost || host == d.cfg.target || (d.reserved != nil && d.reserved(e.Request.Context(), host) == nil) {
		return e.BadRequestError("That hostname is reserved for server infrastructure", nil)
	}
	if f.TLSMode == "acme" && d.cfg.acmeDirectory == "" || f.TLSMode == "imported" && d.cfg.certDir == "" || f.TLSMode != "proxy" && f.TLSMode != "acme" && f.TLSMode != "imported" {
		return e.BadRequestError("Choose a configured TLS mode", nil)
	}
	alias := ""
	if f.AliasTo != "" {
		alias, err = domainHost(f.AliasTo)
		if err != nil || alias == host {
			return e.BadRequestError("Choose a different verified hostname for the same site", nil)
		}
	}
	var bits [24]byte
	if _, err = rand.Read(bits[:]); err != nil {
		return err
	}
	token := hex.EncodeToString(bits[:])
	siteName := e.Request.PathValue("site")
	d.writes.Lock()
	defer d.writes.Unlock()
	existing, already := d.find(host)
	if already && !existing.Removed {
		if existing.Site == siteName && existing.AliasTo == alias && existing.TLSMode == f.TLSMode {
			return e.JSON(200, d.view(existing))
		}
		return domainError(e, errDomainClaim)
	}
	err = e.App.RunInTransaction(func(tx core.App) error {
		if _, err := loadSite(tx, siteName); err != nil {
			return err
		}
		if alias != "" {
			target, ok := d.find(alias)
			if !ok || target.Site != siteName || target.AliasTo != "" || !d.live(target) {
				return errDomainAlias
			}
		}
		var count, siteCount int
		if err := tx.DB().NewQuery(`SELECT count(*), COALESCE(sum(CASE WHEN site={:site} AND removed=0 THEN 1 ELSE 0 END),0) FROM _nb_web_domain`).Bind(dbx.Params{"site": siteName}).Row(&count, &siteCount); err != nil {
			return err
		}
		if (!already && count >= maxDomains) || siteCount >= maxSiteDomains {
			return errDomainLimit
		}
		_, err := tx.DB().NewQuery(`INSERT INTO _nb_web_domain(host,site,token,tls_mode,alias_to) VALUES({:host},{:site},{:token},{:mode},{:alias}) ON CONFLICT(host) DO UPDATE SET site=excluded.site,token=excluded.token,tls_mode=excluded.tls_mode,alias_to=excluded.alias_to,verified_until=0,checked_at=0,removed=0,note=''`).Bind(dbx.Params{"host": host, "site": siteName, "token": token, "mode": f.TLSMode, "alias": alias}).Execute()
		return err
	})
	if err != nil {
		return domainError(e, err)
	}
	if err = d.reload(e.App); err != nil {
		return err
	}
	p, _ := d.find(host)
	return e.JSON(201, d.view(p))
}

func (d *domainService) check(e *core.RequestEvent) error {
	if !d.cfg.enabled() {
		return e.Error(503, "Custom hostname routing is not configured", nil)
	}
	host, err := domainHost(e.Request.PathValue("domain"))
	if err != nil {
		return domainError(e, sql.ErrNoRows)
	}
	p, ok := d.find(host)
	if !ok || p.Removed || p.Site != e.Request.PathValue("site") {
		return domainError(e, sql.ErrNoRows)
	}
	select {
	case d.cap <- struct{}{}:
		defer func() { <-d.cap }()
	default:
		return e.Error(429, "DNS verifier is busy; retry shortly", nil)
	}
	p, err = d.verify(e.App, p, e.Request.Context())
	if err != nil {
		return domainError(e, err)
	}
	if p.TLSMode == "imported" && d.live(p) {
		_ = d.tryImported(p, true)
	}
	return e.JSON(200, d.view(p))
}

func (d *domainService) remove(e *core.RequestEvent) error {
	host, err := domainHost(e.Request.PathValue("domain"))
	if err != nil {
		return domainError(e, sql.ErrNoRows)
	}
	d.writes.Lock()
	defer d.writes.Unlock()
	p, ok := d.find(host)
	if !ok || p.Removed || p.Site != e.Request.PathValue("site") {
		return domainError(e, sql.ErrNoRows)
	}
	if _, err = e.App.DB().NewQuery(`UPDATE _nb_web_domain SET removed=1,verified_until=0,token='',note='' WHERE host={:host}`).Bind(dbx.Params{"host": host}).Execute(); err != nil {
		return err
	}
	d.tlsCache.remove(host)
	if err = d.reload(e.App); err != nil {
		return err
	}
	return e.NoContent(204)
}

func (d *domainService) bind(e *core.ServeEvent) {
	d.installTLS(e)
	g := e.Router.Group(adminPath + "/{site}/domains").Bind(apis.RequireSuperuserAuth())
	g.GET("", func(ev *core.RequestEvent) error { return d.list(ev.App, ev) })
	g.POST("", d.claim).Bind(apis.BodyLimit(4096))
	g.POST("/{domain}/check", d.check).Bind(apis.BodyLimit(1024))
	g.DELETE("/{domain}", d.remove)
}

func publicDomainAssetPath(p string) bool {
	for _, prefix := range []string{"/_", "/api", "/.well-known"} {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return false
		}
	}
	return validPath(p)
}

func (d *domainService) permittedRouting(e *core.RequestEvent, p domain) bool {
	return d.live(p) && publicDomainAssetPath(e.Request.URL.Path) && (e.Request.Method == http.MethodGet || e.Request.Method == http.MethodHead) && (e.Request.TLS == nil || strings.EqualFold(strings.TrimSuffix(e.Request.TLS.ServerName, "."), p.Host))
}

func (d *domainService) route(e *core.RequestEvent, s *service) (handled bool, err error) {
	host, err := authorityHost(e.Request.Host)
	if err != nil {
		return false, nil
	}
	p, known := d.find(host)
	if !known {
		return false, nil
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	if !d.permittedRouting(e, p) {
		return true, e.NotFoundError("Not found", nil)
	}
	if p.AliasTo != "" {
		target, ok := d.find(p.AliasTo)
		if !ok || !d.live(target) || target.Site != p.Site || target.AliasTo != "" {
			return true, e.NotFoundError("Not found", nil)
		}
		if site, err := loadSite(e.App, p.Site); err != nil || site.Active == "" {
			return true, e.NotFoundError("Not found", nil)
		}
		redirectTo := url.URL{Scheme: "https", Host: target.Host, Path: e.Request.URL.Path, RawQuery: e.Request.URL.RawQuery}
		http.Redirect(e.Response, e.Request, redirectTo.String(), http.StatusPermanentRedirect)
		return true, nil
	}
	return true, s.serveSite(e, p.Site, strings.TrimPrefix(e.Request.URL.Path, "/"), "")
}
