package requestpolicy

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
)

// Sample is synthetic input. Path is the decoded URL path, without query.
// Site/SitePath are optional frontend adapter hints, not a remote destination.
type Sample struct {
	Host     string      `json:"host"`
	Path     string      `json:"path"`
	Method   string      `json:"method"`
	Query    url.Values  `json:"query,omitempty"`
	Headers  http.Header `json:"headers,omitempty"`
	Site     string      `json:"site,omitempty"`
	SitePath string      `json:"sitePath,omitempty"`
}

// RuleEvaluator must be read-only: no dispatch, writes, network calls or
// counters. It should call the same decision code that evaluates live rules.
type RuleEvaluator func(context.Context, Sample) (any, error)

type NamedEvaluator struct {
	Name     string
	Evaluate RuleEvaluator
}

type simulationInput struct {
	Sample
	FirewallDraft *[]FirewallRule `json:"firewallDraft,omitempty"`
}

type adapterResult struct {
	Name     string `json:"name"`
	Status   string `json:"status"`
	Decision any    `json:"decision,omitempty"`
}

type simulationResult struct {
	Policy         string          `json:"policy"`
	Firewall       FirewallResult  `json:"firewall"`
	ServiceGateIDs []string        `json:"serviceGateIds"`
	Adapters       []adapterResult `json:"adapters"`
}

func (s Sample) validate() (Sample, error) {
	s.Host = normalizeHost(s.Host)
	if s.Host == "" || !validPath(s.Path) || strings.Contains(s.Path, "%") {
		return s, errors.New("provide a valid hostname and a canonical decoded path")
	}
	if len(s.Method) > 32 || !httpToken.MatchString(s.Method) || s.Method != strings.ToUpper(s.Method) {
		return s, errors.New("provide an uppercase HTTP method")
	}
	if s.Site == "" && s.SitePath != "" || s.Site != "" && (!identifier.MatchString(s.Site) || !validPath(s.SitePath) || strings.Contains(s.SitePath, "%")) {
		return s, errors.New("provide both a valid site ID and a canonical site-relative path, or neither")
	}
	if len(s.Headers) > 32 || len(s.Query) > 32 {
		return s, errors.New("too many headers or query keys")
	}
	canonical := make(http.Header, len(s.Headers))
	for name, vals := range s.Headers {
		key := http.CanonicalHeaderKey(name)
		if len(name) > 80 || !httpToken.MatchString(name) || key == "Host" || canonical[key] != nil || len(vals) == 0 || len(vals) > 8 {
			return s, errors.New("invalid or duplicate header")
		}
		for _, v := range vals {
			if len(v) > 4096 || !safeHeader(v) {
				return s, errors.New("invalid header value")
			}
		}
		canonical[key] = vals
	}
	for k, vals := range s.Query {
		if len(k) > 256 || len(vals) > 8 || !safeHeader(k) {
			return s, errors.New("invalid query key")
		}
		for _, v := range vals {
			if len(v) > 4096 || !safeHeader(v) {
				return s, errors.New("invalid query value")
			}
		}
	}
	s.Headers = canonical
	return s, nil
}

func (p *engine) simulate(ctx context.Context, in simulationInput) (simulationResult, error) {
	out := simulationResult{Policy: "active", ServiceGateIDs: []string{}, Adapters: []adapterResult{}}
	s, err := in.Sample.validate()
	if err != nil {
		return out, err
	}
	rules := p.firewall
	if in.FirewallDraft != nil {
		rules, err = compileRules(*in.FirewallDraft)
		if err != nil {
			return out, err
		}
		out.Policy = "draft"
	}
	paths := policyPaths(p.app, s.Path)
	out.Firewall = evaluateFirewall(rules, s.Host, s.Method, paths, s.Headers)
	if out.Firewall.Verdict == "allow" {
		for _, gate := range p.trust.gatesFor(s.Method, paths) {
			out.ServiceGateIDs = append(out.ServiceGateIDs, gate.config.ID)
		}
	}
	for _, adapter := range p.evaluators {
		entry := adapterResult{Name: adapter.Name, Status: "not-reached"}
		if out.Firewall.Verdict == "allow" {
			// Give each optional adapter immutable-by-copy inputs. Do not return raw
			// adapter errors: configuration or sample data could be embedded in them.
			copied := s
			copied.Headers = s.Headers.Clone()
			copied.Query = make(url.Values, len(s.Query))
			for key, vals := range s.Query {
				copied.Query[key] = append([]string(nil), vals...)
			}
			entry.Decision, err = adapter.Evaluate(ctx, copied)
			if err != nil {
				entry.Status, entry.Decision = "unavailable", nil
			} else if entry.Decision == nil {
				entry.Status = "not-applicable"
			} else {
				entry.Status = "evaluated"
			}
		}
		out.Adapters = append(out.Adapters, entry)
	}
	return out, nil
}

type firewallSummary struct {
	ID     string `json:"id"`
	Action string `json:"action"`
	Hits   uint64 `json:"hits"`
}

type gateSummary struct {
	ID       string   `json:"id"`
	Paths    []string `json:"paths"`
	Methods  []string `json:"methods,omitempty"`
	Issuers  []string `json:"issuers"`
	Audience string   `json:"audience"`
}

func (p *engine) bindAdmin(r *router.Router[*core.RequestEvent]) {
	admin := r.Group(Base).Bind(apis.RequireSuperuserAuth()).BindFunc(func(e *core.RequestEvent) error {
		e.Response.Header().Set("Cache-Control", "private, no-store")
		return e.Next()
	})
	admin.GET("/status", func(e *core.RequestEvent) error {
		rules := make([]firewallSummary, 0, len(p.firewall))
		for _, rule := range p.firewall {
			rules = append(rules, firewallSummary{ID: rule.ID, Action: rule.Action, Hits: p.counters[rule.ID].hits.Load()})
		}
		gates := make([]gateSummary, 0, len(p.trust.gates))
		for _, gate := range p.trust.gates {
			g := gate.config
			gates = append(gates, gateSummary{g.ID, g.Paths, g.Methods, g.Issuers, g.Audience})
		}
		names := make([]string, 0, len(p.evaluators))
		for _, eval := range p.evaluators {
			names = append(names, eval.Name)
		}
		return e.JSON(http.StatusOK, map[string]any{"firewall": rules, "serviceRoutes": gates, "adapters": names, "discoveryEnabled": p.discovery != nil})
	})
	admin.GET("/discovery", func(e *core.RequestEvent) error { return e.JSON(http.StatusOK, p.discovery.report()) })
	admin.POST("/simulate", func(e *core.RequestEvent) error {
		var in *simulationInput
		if err := decode(http.MaxBytesReader(e.Response, e.Request.Body, maxConfig), &in); err != nil || in == nil {
			return e.BadRequestError("Expected one valid bounded simulation JSON object.", nil)
		}
		out, err := p.simulate(e.Request.Context(), *in)
		if err != nil {
			return e.BadRequestError(err.Error(), nil)
		}
		return e.JSON(http.StatusOK, out)
	})
}
