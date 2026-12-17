package requestpolicy

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/segz7448/novabase/core"
)

var (
	identifier       = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,80}$`)
	httpToken        = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	dnsLabel         = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	encodedSeparator = regexp.MustCompile(`(?i)%2f|%5c`)
)

// Selector values within each field are alternatives. Different fields are ANDed.
// Paths are decoded, case-sensitive exact paths or subtrees ending in /*.
type Selector struct {
	Hosts   []string          `json:"hosts,omitempty"`
	Paths   []string          `json:"paths,omitempty"`
	Methods []string          `json:"methods,omitempty"`
	Headers []HeaderCondition `json:"headers,omitempty"`
}

type HeaderCondition struct {
	Name  string `json:"name"`
	Op    string `json:"op"` // present, absent, equals, prefix
	Value string `json:"value,omitempty"`
}

type FirewallRule struct {
	ID     string   `json:"id"`
	Action string   `json:"action"` // log (continue), allow or block (terminal)
	Match  Selector `json:"match"`
}

type FirewallResult struct {
	Verdict string    `json:"verdict"`
	RuleID  string    `json:"ruleId,omitempty"`
	Hits    []RuleHit `json:"hits"`
}

type RuleHit struct {
	ID     string `json:"id"`
	Action string `json:"action"`
}

func compileRules(rules []FirewallRule) ([]FirewallRule, error) {
	if len(rules) > 200 {
		return nil, errors.New("at most 200 firewall rules are allowed")
	}
	out := make([]FirewallRule, 0, len(rules))
	ids := make(map[string]bool, len(rules))
	for i, r := range rules {
		if !identifier.MatchString(r.ID) || ids[r.ID] {
			return nil, fmt.Errorf("firewall rule %d has an invalid or duplicate ID", i+1)
		}
		if r.Action != "allow" && r.Action != "log" && r.Action != "block" {
			return nil, fmt.Errorf("firewall rule %s: unsupported action", r.ID)
		}
		s, err := compileSelector(r.Match)
		if err != nil {
			return nil, fmt.Errorf("firewall rule %s: %w", r.ID, err)
		}
		ids[r.ID] = true
		r.Match = s
		out = append(out, r)
	}
	return out, nil
}

func compileSelector(s Selector) (Selector, error) {
	if len(s.Hosts) > 32 || len(s.Paths) > 64 || len(s.Methods) > 32 || len(s.Headers) > 16 {
		return Selector{}, errors.New("too many selector entries")
	}
	s.Hosts, s.Paths, s.Methods, s.Headers = slices.Clone(s.Hosts), slices.Clone(s.Paths), slices.Clone(s.Methods), slices.Clone(s.Headers)
	for i, h := range s.Hosts {
		bare := strings.TrimPrefix(h, "*.")
		normalized := normalizeHost(bare)
		if normalized == "" || !strings.EqualFold(bare, normalized) || (h != bare && (strings.Contains(normalized, ":") || !strings.Contains(normalized, "."))) {
			return Selector{}, errors.New("invalid host selector; use a hostname without a port or a *.domain suffix")
		}
		s.Hosts[i] = strings.TrimSuffix(strings.ToLower(h), ".")
	}
	for _, p := range s.Paths {
		base := p
		if strings.HasSuffix(base, "/*") {
			base = strings.TrimSuffix(base, "*")
		}
		if !validPath(base) || strings.ContainsAny(base, "*%") {
			return Selector{}, errors.New("use a canonical decoded path, optionally ending in /*")
		}
	}
	for _, m := range s.Methods {
		if len(m) > 32 || m != strings.ToUpper(m) || !httpToken.MatchString(m) {
			return Selector{}, errors.New("invalid HTTP method selector")
		}
	}
	for i, h := range s.Headers {
		if len(h.Name) > 80 || !httpToken.MatchString(h.Name) || strings.EqualFold(h.Name, "Host") {
			return Selector{}, errors.New("invalid header selector; use hosts for Host")
		}
		if len(h.Value) > 1024 || !safeHeader(h.Value) {
			return Selector{}, errors.New("invalid header selector value")
		}
		switch h.Op {
		case "present", "absent":
			if h.Value != "" {
				return Selector{}, errors.New("present and absent take no value")
			}
		case "prefix":
			if h.Value == "" {
				return Selector{}, errors.New("prefix requires a nonempty value")
			}
		case "equals":
		default:
			return Selector{}, errors.New("invalid header operator")
		}
		s.Headers[i].Name = http.CanonicalHeaderKey(h.Name)
	}
	return s, nil
}

func safeHeader(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 && s[i] != '\t' || s[i] == 0x7f {
			return false
		}
	}
	return true
}

func validPath(p string) bool {
	if len(p) < 1 || len(p) > 4096 || p[0] != '/' || strings.ContainsAny(p, `\?#`) || !safeHeader(p) || strings.ContainsAny(p, "\t") {
		return false
	}
	clean := path.Clean(p)
	return clean == p || (clean != "/" && clean+"/" == p)
}

func normalizeHost(host string) string {
	if split, _, err := net.SplitHostPort(host); err == nil {
		host = split
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if len(host) > 253 || host == "" {
		return ""
	}
	if addr, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")); err == nil && addr.Zone() == "" {
		return addr.String()
	}
	for _, p := range strings.Split(host, ".") {
		if !dnsLabel.MatchString(p) {
			return ""
		}
	}
	return host
}

func (s Selector) pathMatches(paths []string) bool {
	if len(s.Paths) == 0 {
		return true
	}
	for _, pattern := range s.Paths {
		base, subtree := strings.CutSuffix(pattern, "*")
		for _, p := range paths {
			if p == pattern || (subtree && (strings.HasPrefix(p, base) || p == strings.TrimSuffix(base, "/"))) {
				return true
			}
		}
	}
	return false
}

func (s Selector) matches(host, method string, paths []string, hdr http.Header) bool {
	if !s.pathMatches(paths) {
		return false
	}
	if len(s.Hosts) > 0 && !slices.ContainsFunc(s.Hosts, func(pattern string) bool {
		suffix, wildcard := strings.CutPrefix(pattern, "*")
		return pattern == host || (wildcard && strings.HasSuffix(host, suffix) && host != suffix)
	}) {
		return false
	}
	if len(s.Methods) != 0 && !slices.Contains(s.Methods, method) && !(method == http.MethodHead && slices.Contains(s.Methods, http.MethodGet)) {
		return false
	}
	for _, cond := range s.Headers {
		vals, present := hdr[cond.Name]
		switch cond.Op {
		case "present":
			if !present {
				return false
			}
		case "absent":
			if present {
				return false
			}
		// A positive literal condition accepts only one field value. Ambiguous
		// repeated values do not get interpreted as an allow condition.
		case "equals":
			if len(vals) != 1 || vals[0] != cond.Value {
				return false
			}
		case "prefix":
			if len(vals) != 1 || !strings.HasPrefix(vals[0], cond.Value) {
				return false
			}
		}
	}
	return true
}

func evaluateFirewall(rules []FirewallRule, host, method string, paths []string, hdr http.Header) FirewallResult {
	out := FirewallResult{Verdict: "allow", Hits: []RuleHit{}}
	for _, r := range rules {
		if !r.Match.matches(host, method, paths, hdr) {
			continue
		}
		out.Hits = append(out.Hits, RuleHit{r.ID, r.Action})
		if r.Action != "log" {
			out.Verdict, out.RuleID = r.Action, r.ID
			break
		}
	}
	return out
}

func policyPaths(app core.App, p string) []string {
	const root = "/api/collections/"
	remainder, ok := strings.CutPrefix(p, root)
	if !ok {
		return []string{p}
	}
	name, tail, separated := strings.Cut(remainder, "/")
	if name == "" {
		return []string{p}
	}
	c, err := app.FindCachedCollectionByNameOrId(name)
	if err != nil || c == nil {
		return []string{p}
	}
	var out []string
	if separated {
		tail = "/" + tail
	}
	for _, alias := range []string{p, root + c.Name + tail, root + c.Id + tail} {
		if !slices.Contains(out, alias) {
			out = append(out, alias)
		}
	}
	return out
}

func validRequestPath(u *url.URL) bool {
	return u != nil && validPath(u.Path) && !strings.Contains(u.Path, "%") && !encodedSeparator.MatchString(u.EscapedPath())
}
