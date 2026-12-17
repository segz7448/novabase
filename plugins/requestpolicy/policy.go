// Package requestpolicy provides NovaBase's optional local request firewall,
// route-specific service JWT verification, dry-run simulator and API discovery.
package requestpolicy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/router"
)

const (
	Base       = "/api/request-policy"
	maxConfig  = 512 << 10
	maxOpenAPI = 16 << 20
)

// Policy is the on-disk, version-controlled configuration format. Only a
// server operator can activate a configuration; Studio can preview drafts.
type Policy struct {
	Firewall      []FirewallRule `json:"firewall,omitempty"`
	Issuers       []Issuer       `json:"issuers,omitempty"`
	ServiceRoutes []TokenGate    `json:"serviceRoutes,omitempty"`
}

// Config names local files, not remotely fetched URLs.
type Config struct {
	PolicyFile  string
	OpenAPIFile string
	Evaluators  []NamedEvaluator
}

type ruleCounter struct {
	hits          atomic.Uint64
	lastLogMinute atomic.Int64
}

type engine struct {
	app        core.App
	firewall   []FirewallRule
	trust      trustPolicy
	discovery  *discovery
	evaluators []NamedEvaluator
	counters   map[string]*ruleCounter
}

func readLocalFile(name string, limit int64) ([]byte, error) {
	if name == "" {
		return nil, nil
	}
	info, err := os.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("expected a regular file within the size limit")
	}
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("file exceeds the size limit")
	}
	return b, nil
}

func decode(body io.Reader, dst any) error {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("expected one JSON object")
	}
	return nil
}

func newEngine(app core.App, settings Policy, contract []byte, evaluators []NamedEvaluator) (*engine, error) {
	fw, err := compileRules(settings.Firewall)
	if err != nil {
		return nil, err
	}
	trust, err := compileTrust(settings.Issuers, settings.ServiceRoutes)
	if err != nil {
		return nil, err
	}
	d, err := newDiscovery(contract)
	if err != nil {
		return nil, err
	}
	if len(evaluators) > 8 {
		return nil, errors.New("at most 8 simulator adapters are allowed")
	}
	unique := map[string]bool{"firewall": true}
	for _, eval := range evaluators {
		if !identifier.MatchString(eval.Name) || unique[eval.Name] || eval.Evaluate == nil {
			return nil, errors.New("invalid or duplicate evaluator")
		}
		unique[eval.Name] = true
	}
	counters := make(map[string]*ruleCounter, len(fw))
	for _, rule := range fw {
		counters[rule.ID] = new(ruleCounter)
	}
	return &engine{app: app, firewall: fw, trust: trust, discovery: d, evaluators: append([]NamedEvaluator(nil), evaluators...), counters: counters}, nil
}

func Register(app core.App, cfg Config) error {
	settings := &Policy{}
	if cfg.PolicyFile != "" {
		data, err := readLocalFile(cfg.PolicyFile, maxConfig)
		if err != nil {
			return fmt.Errorf("request policy file: %w", err)
		}
		if err := decode(bytes.NewReader(data), &settings); err != nil || settings == nil {
			return errors.New("request policy file must be a valid JSON policy object with supported fields")
		}
	}
	spec, err := readLocalFile(cfg.OpenAPIFile, maxOpenAPI)
	if err != nil {
		return fmt.Errorf("discovery contract file: %w", err)
	}
	p, err := newEngine(app, *settings, spec, cfg.Evaluators)
	if err != nil {
		return fmt.Errorf("request policy: %w", err)
	}
	app.OnServe().Bind(&hook.Handler[*core.ServeEvent]{Id: "novaRequestPolicy", Priority: -1000000, Func: func(e *core.ServeEvent) error {
		p.bindAdmin(e.Router)
		if p.discovery != nil {
			e.Router.Bind(&hook.Handler[*core.RequestEvent]{Id: "novaApiDiscovery", Priority: apis.DefaultPanicRecoverMiddlewarePriority - 1, Func: p.discover})
		}
		if err := e.Next(); err != nil {
			return err
		}
		// Wrap the final HTTP handler, including host dispatch, hosted cache and
		// redirects installed by normal OnServe hooks. Never replace NovaBase auth.
		if p.active() && e.Server != nil && e.Server.Handler != nil {
			e.Server.Handler = p.wrap(e.Server.Handler)
		}
		return nil
	}})
	return nil
}

func (p *engine) active() bool { return len(p.firewall) != 0 || len(p.trust.gates) != 0 }

func (p *engine) check(r *http.Request) (*http.Request, error) {
	// Drop an inherited service identity when entering an internal subrequest;
	// subrequests authenticate independently using their effective headers.
	if _, inherited := ServiceIdentity(r.Context()); inherited {
		r = r.WithContext(context.WithValue(r.Context(), identityKey{}, nil))
	}
	if !validRequestPath(r.URL) {
		return r, router.NewBadRequestError("Noncanonical request path.", nil)
	}
	host := normalizeHost(r.Host)
	if host == "" {
		return r, router.NewBadRequestError("Invalid request host.", nil)
	}
	paths := policyPaths(p.app, r.URL.Path)
	if len(p.firewall) != 0 {
		for _, rule := range p.firewall {
			if rule.Match.pathMatches(paths) {
				r = apis.WithoutSharedResponseCache(r)
				break
			}
		}
		result := evaluateFirewall(p.firewall, host, r.Method, paths, r.Header)
		for _, hit := range result.Hits {
			c := p.counters[hit.ID]
			count := c.hits.Add(1)
			if hit.Action != "allow" {
				minute := time.Now().Unix() / 60
				prev := c.lastLogMinute.Load()
				if minute > prev && c.lastLogMinute.CompareAndSwap(prev, minute) {
					p.app.Logger().Warn("Application firewall rule matched", "rule", hit.ID, "action", hit.Action, "totalHits", count)
				}
			}
		}
		if result.Verdict == "block" {
			return r, router.NewForbiddenError("Request blocked by application firewall.", nil)
		}
	}
	for _, gate := range p.trust.gates {
		if gate.selector.pathMatches(paths) {
			r = apis.WithoutSharedResponseCache(r)
			break
		}
	}
	if gates := p.trust.gatesFor(r.Method, paths); len(gates) > 0 {
		identity, ok := p.trust.verify(r.Header, gates)
		if !ok {
			return r, router.NewUnauthorizedError("A valid service bearer token is required.", nil)
		}
		r = r.WithContext(context.WithValue(r.Context(), identityKey{}, identity))
	}
	return r, nil
}

func (p *engine) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, err := p.check(r)
		if err != nil {
			w.Header().Set("Cache-Control", "private, no-store")
			if router.ToApiError(err).Status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", `Bearer`)
			}
			router.ErrorHandler(w, r, err)
			return
		}
		r = apis.WithInternalRoutePolicy(r, p.check)
		if apis.IsSharedResponseCacheDisabled(r) {
			w = &privateWriter{ResponseWriter: w}
			w.Header().Set("Cache-Control", "private, no-store")
		}
		next.ServeHTTP(w, r)
	})
}

type privateWriter struct{ http.ResponseWriter }

func (w *privateWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *privateWriter) WriteHeader(n int) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.ResponseWriter.WriteHeader(n)
}
func (w *privateWriter) Write(body []byte) (int, error) {
	w.Header().Set("Cache-Control", "private, no-store")
	return w.ResponseWriter.Write(body)
}
func (w *privateWriter) FlushError() error {
	w.Header().Set("Cache-Control", "private, no-store")
	return http.NewResponseController(w.ResponseWriter).Flush()
}
func (w *privateWriter) Flush() { _ = w.FlushError() }
func (w *privateWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func (p *engine) discover(e *core.RequestEvent) error {
	// Router middleware is used only for discovery: ServeMux has assigned the
	// trusted route pattern and captures here. Pre-routing blocks aren't counted.
	var method, path string
	if e.Request.Pattern != "" && strings.HasPrefix(e.Request.URL.Path, "/api/") {
		method, path = requestOperation(e.App, e.Request)
	}
	err := e.Next()
	status := e.Status()
	if err == nil && status >= 200 && status < 300 && path != "" {
		p.discovery.observe(method, path, time.Now())
	}
	return err
}
