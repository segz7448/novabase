// Package ipfirewall enforces an optional API and Studio network policy before auth.
package ipfirewall

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
)

const Base = "/api/ip-firewall"

type Config struct {
	Allow          string
	Deny           string
	TrustedProxies string
}

type policy struct{ allow, deny, proxies []netip.Prefix }

func parseList(input string) ([]netip.Prefix, error) {
	if strings.TrimSpace(input) == "" {
		return nil, nil
	}
	entries := strings.Split(input, ",")
	if len(entries) > 512 {
		return nil, fmt.Errorf("at most 512 entries are supported")
	}
	var result []netip.Prefix
	for _, raw := range entries {
		value := strings.TrimSpace(raw)
		var p netip.Prefix
		if addr, err := netip.ParseAddr(value); err == nil && addr.Zone() == "" {
			addr = addr.Unmap()
			p = netip.PrefixFrom(addr, addr.BitLen())
		} else {
			p, err = netip.ParsePrefix(value)
			if err != nil || p.Addr().Is4In6() {
				return nil, fmt.Errorf("expected an IPv4 or IPv6 address or CIDR")
			}
		}
		result = append(result, p.Masked())
	}
	return result, nil
}

func Register(app core.App, config Config) error {
	allow, err := parseList(config.Allow)
	if err != nil {
		return fmt.Errorf("NOVABASE_IP_ALLOW: %w", err)
	}
	deny, err := parseList(config.Deny)
	if err != nil {
		return fmt.Errorf("NOVABASE_IP_DENY: %w", err)
	}
	proxies, err := parseList(config.TrustedProxies)
	if err != nil {
		return fmt.Errorf("NOVABASE_IP_TRUSTED_PROXIES: %w", err)
	}
	p := policy{allow, deny, proxies}
	active := len(p.allow)+len(p.deny) > 0
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if active {
			e.App.Logger().Warn("IP firewall is active for the API and Studio, including /api/health; allow administrator and health-probe networks, and retain server access to remove the policy and restart if needed")
			e.Router.Bind(&hook.Handler[*core.RequestEvent]{Id: "novaIPFirewall", Priority: apis.DefaultLoadAuthTokenMiddlewarePriority - 1, Func: p.guard})
		}
		e.Router.GET(Base+"/admin", func(e *core.RequestEvent) error {
			return e.JSON(200, map[string]any{"enabled": active, "allow": prefixStrings(p.allow), "deny": prefixStrings(p.deny), "trustedProxies": prefixStrings(p.proxies)})
		}).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})
	return nil
}
func prefixStrings(in []netip.Prefix) []string {
	out := make([]string, 0, len(in))
	for _, p := range in {
		out = append(out, p.String())
	}
	return out
}
func contains(in []netip.Prefix, addr netip.Addr) bool {
	for _, p := range in {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
func (p policy) guard(e *core.RequestEvent) error {
	path := e.Request.URL.Path
	if path != "/api" && !strings.HasPrefix(path, "/api/") && path != "/_" && !strings.HasPrefix(path, "/_/") {
		return e.Next()
	}
	// A reverse proxy or browser must not cache a protected Studio response
	// and later serve it without this request-level policy check.
	e.Response.Header().Set("Cache-Control", "private, no-store")
	addr, ok := p.address(e)
	if !ok || contains(p.deny, addr) || (len(p.allow) > 0 && !contains(p.allow, addr)) {
		return e.ForbiddenError("This network is not allowed to access the API or Studio.", nil)
	}
	return e.Next()
}
func (p policy) address(e *core.RequestEvent) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(e.RemoteIP())
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, false
	}
	addr = addr.Unmap()
	if !contains(p.proxies, addr) {
		return addr, true
	}
	// A trusted proxy must append the source to X-Forwarded-For. Walk from
	// the socket peer toward the client and stop at the first untrusted hop.
	right := e.Request.Header.Values("X-Forwarded-For")
	if len(right) == 0 {
		return netip.Addr{}, false
	}
	header := strings.Join(right, ",")
	if len(header) > 8192 {
		return netip.Addr{}, false
	}
	hops := strings.Split(header, ",")
	if len(hops) > 32 {
		return netip.Addr{}, false
	}
	for i := len(hops) - 1; i >= 0; i-- {
		hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil || hop.Zone() != "" {
			return netip.Addr{}, false
		}
		addr = hop.Unmap()
		if !contains(p.proxies, addr) {
			return addr, true
		}
	}
	// An all-proxy chain does not identify a client.
	return netip.Addr{}, false
}
