// Package calls implements the native, single-node NovaBase audio/video service.
package calls

import (
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	MaxRoomParticipants = 12
	maxSessions         = 48
	maxTransports       = 192
	defaultRelayMin     = 55000
	defaultRelayMax     = 55511
)

// Config describes the single media listener and the optional colocated TURN listeners.
// BindIP and AdvertiseIP are numeric addresses of the same family; TURNHost may be a DNS name.
// TLS is optional but both certificate and key must be supplied together.
type Config struct {
	BindIPv6, AdvertiseIPv6                  string
	TURNHostIPv6                             string
	DeviceGuard                              DeviceGuardConfig
	nodeGuard                                *nodeGuard
	AlternateEdges                           []AlternateEdge
	edgeNotice                               func()
	CollectionSessions, CollectionTransports int
	PersonalCollections                      []string
	Edge                                     *EdgeConfig
	BindIP, AdvertiseIP                      string
	LocalDevelopment                         bool
	MediaPort                                int
	TURNHost                                 string
	TURNPort, TURNtlsPort                    int
	TLSCertFile, TLSKeyFile                  string
	RelayMin, RelayMax                       int
}

// ConfigFromEnv returns nil when calls are disabled (the default).
func ConfigFromEnv() (*Config, error) {
	enabled := os.Getenv("NOVABASE_CALLS")
	if enabled == "" || enabled == "0" {
		return nil, nil
	}
	if enabled != "1" {
		return nil, fmt.Errorf("NOVABASE_CALLS must be 0 or 1")
	}
	local := envDefault("NOVABASE_CALLS_LOCAL_DEVELOPMENT", "0")
	if local != "0" && local != "1" {
		return nil, fmt.Errorf("NOVABASE_CALLS_LOCAL_DEVELOPMENT must be 0 or 1")
	}
	guard, err := guardConfig()
	if err != nil {
		return nil, err
	}
	c := &Config{
		BindIPv6: os.Getenv("NOVABASE_CALLS_BIND_IPV6"), AdvertiseIPv6: os.Getenv("NOVABASE_CALLS_ADVERTISE_IPV6"),
		TURNHostIPv6:        os.Getenv("NOVABASE_CALLS_TURN_HOST_IPV6"),
		DeviceGuard:         guard,
		PersonalCollections: strings.FieldsFunc(os.Getenv("NOVABASE_CALLS_PERSONAL_COLLECTIONS"), func(r rune) bool { return r == ',' || r == ' ' }),
		LocalDevelopment:    local == "1",
		BindIP:              envDefault("NOVABASE_CALLS_BIND_IP", "127.0.0.1"),
		AdvertiseIP:         os.Getenv("NOVABASE_CALLS_ADVERTISE_IP"),
		TURNHost:            os.Getenv("NOVABASE_CALLS_TURN_HOST"),
		TLSCertFile:         os.Getenv("NOVABASE_CALLS_TURN_CERT"),
		TLSKeyFile:          os.Getenv("NOVABASE_CALLS_TURN_KEY"),
	}
	for _, spec := range []struct {
		name   string
		target *int
		limit  int
	}{
		{"NOVABASE_CALLS_COLLECTION_SESSIONS", &c.CollectionSessions, maxSessions},
		{"NOVABASE_CALLS_COLLECTION_TRANSPORTS", &c.CollectionTransports, maxTransports},
	} {
		n, err := strconv.Atoi(envDefault(spec.name, strconv.Itoa(spec.limit)))
		if err != nil || n < 1 || n > spec.limit {
			return nil, fmt.Errorf("%s must be between 1 and %d", spec.name, spec.limit)
		}
		*spec.target = n
	}
	for _, p := range []struct {
		name     string
		target   *int
		fallback int
	}{
		{"NOVABASE_CALLS_MEDIA_PORT", &c.MediaPort, 50000},
		{"NOVABASE_CALLS_TURN_PORT", &c.TURNPort, 3478},
		{"NOVABASE_CALLS_TURNS_PORT", &c.TURNtlsPort, 5349},
		{"NOVABASE_CALLS_RELAY_MIN", &c.RelayMin, defaultRelayMin},
		{"NOVABASE_CALLS_RELAY_MAX", &c.RelayMax, defaultRelayMax},
	} {
		n, err := strconv.Atoi(envDefault(p.name, strconv.Itoa(p.fallback)))
		if err != nil || n < 0 || n > 65535 {
			return nil, fmt.Errorf("%s must be a port number", p.name)
		}
		*p.target = n
	}
	if edgeAddress := os.Getenv("NOVABASE_CALLS_EDGE_ADDRESS"); edgeAddress != "" {
		c.Edge = &EdgeConfig{Address: edgeAddress, Name: os.Getenv("NOVABASE_CALLS_EDGE_IDENTITY"),
			CAFile: os.Getenv("NOVABASE_CALLS_EDGE_CA"), CertFile: os.Getenv("NOVABASE_CALLS_CONTROL_CERT"), KeyFile: os.Getenv("NOVABASE_CALLS_CONTROL_KEY")}
	}
	if path := os.Getenv("NOVABASE_CALLS_EDGE_ALTERNATES_FILE"); path != "" {
		var err error
		c.AlternateEdges, err = loadAlternateEdges(path)
		if err != nil {
			return nil, fmt.Errorf("load Calls alternate relays: %w", err)
		}
	}
	return c, nil
}

var hostPattern = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9.-]{0,251}[a-zA-Z0-9])?$`)

func (c *Config) validate() error {
	if c.CollectionSessions == 0 {
		c.CollectionSessions = maxSessions
	}
	if c.CollectionTransports == 0 {
		c.CollectionTransports = maxTransports
	}
	if c.CollectionSessions < 1 || c.CollectionSessions > maxSessions || c.CollectionTransports < 1 || c.CollectionTransports > maxTransports {
		return fmt.Errorf("invalid Calls auth collection quota")
	}

	bind, ok := specificIP(c.BindIP)
	if !ok {
		return fmt.Errorf("calls bind address must be a specific numeric IP; wildcard addresses are not accepted")
	}
	c.BindIP = bind.String()
	if c.LocalDevelopment && !bind.IsLoopback() {
		return fmt.Errorf("calls local development requires a loopback bind address")
	}
	if c.AdvertiseIP == "" {
		c.AdvertiseIP = c.BindIP
	}
	advertised, ok := specificIP(c.AdvertiseIP)
	if !ok || advertised.Is4() != bind.Is4() {
		return fmt.Errorf("calls advertise address must be a numeric IP of the same family as the bind address")
	}
	c.AdvertiseIP = advertised.String()
	if c.TURNHost == "" {
		c.TURNHost = c.AdvertiseIP
	}
	if ip, err := netip.ParseAddr(c.TURNHost); err == nil {
		if parsed, ok := specificIP(c.TURNHost); !ok || parsed.Is4() != bind.Is4() {
			return fmt.Errorf("calls TURN address must be a specific IP of the same family as the bind address")
		}
		c.TURNHost = ip.String()
	} else if !hostPattern.MatchString(c.TURNHost) || strings.Contains(c.TURNHost, "..") {
		return fmt.Errorf("calls TURN host must be a DNS name or numeric IP without a port")
	}
	if c.BindIPv6 != "" {
		second, ok := specificIP(c.BindIPv6)
		if !bind.Is4() || !ok || !second.Is6() || c.Edge != nil {
			return fmt.Errorf("dual-stack Calls needs primary IPv4 and a dedicated direct IPv6 bind")
		}
		c.BindIPv6 = second.String()
		if c.AdvertiseIPv6 == "" {
			c.AdvertiseIPv6 = c.BindIPv6
		}
		shown, ok := specificIP(c.AdvertiseIPv6)
		if !ok || !shown.Is6() || !c.LocalDevelopment && (!publicIP(shown) || !publicIP(advertised)) || c.LocalDevelopment && !second.IsLoopback() {
			return fmt.Errorf("dual-stack Calls needs two public advertised addresses, or loopback in local development")
		}
		c.AdvertiseIPv6 = shown.String()
		if c.TURNHostIPv6 == "" {
			if _, err := netip.ParseAddr(c.TURNHost); err == nil {
				c.TURNHostIPv6 = c.AdvertiseIPv6
			} else {
				c.TURNHostIPv6 = c.TURNHost
			}
		}
		if v, err := netip.ParseAddr(c.TURNHostIPv6); err == nil {
			if !v.Is6() || v.Is4In6() {
				return fmt.Errorf("IPv6 TURN host is not IPv6")
			}
		} else if !hostPattern.MatchString(c.TURNHostIPv6) || strings.Contains(c.TURNHostIPv6, "..") {
			return fmt.Errorf("invalid IPv6 TURN hostname")
		}
	} else if c.AdvertiseIPv6 != "" || c.TURNHostIPv6 != "" {
		return fmt.Errorf("secondary IPv6 Calls address requires an explicit bind")
	}

	if c.RelayMin == 0 && c.RelayMax == 0 {
		c.RelayMin, c.RelayMax = defaultRelayMin, defaultRelayMax
	}
	if c.RelayMin < 1024 || c.RelayMax > 65534 || c.RelayMax-c.RelayMin < 31 {
		return fmt.Errorf("calls relay port range needs at least 32 ports between 1024 and 65534")
	}
	if (c.TLSCertFile == "") != (c.TLSKeyFile == "") || c.TLSCertFile != "" && c.TURNtlsPort == 0 {
		return fmt.Errorf("calls TURN TLS requires a certificate, a key and a TLS port")
	}
	for _, port := range []int{c.MediaPort, c.TURNPort, c.TURNtlsPort} {
		if port < 0 || port > 65535 || port >= c.RelayMin && port <= c.RelayMax {
			return fmt.Errorf("calls listener port is invalid or overlaps relay range")
		}
	}
	if c.MediaPort != 0 && c.MediaPort == c.TURNPort || c.TLSCertFile != "" && c.TURNPort == c.TURNtlsPort {
		return fmt.Errorf("calls listener ports collide")
	}
	if c.Edge != nil && (!bind.IsLoopback() || c.MediaPort == 0 || !c.hasMediaRoute()) {
		return fmt.Errorf("Calls edge mode requires a loopback phone bind, stable media port and routable advertised address")
	}
	return nil
}

func specificIP(s string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(s)
	return ip, err == nil && ip.Zone() == "" && !ip.Is4In6() && (ip.IsGlobalUnicast() || ip.IsLoopback())
}

var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}

var globalIPv6 = netip.MustParsePrefix("2000::/3")

func publicIP(ip netip.Addr) bool {
	if ip.Zone() != "" || ip.Is4In6() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is6() && !globalIPv6.Contains(ip) {
		return false
	}
	for _, prefix := range nonPublicPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func (c Config) hasMediaRoute() bool {
	return c.LocalDevelopment || publicIP(netip.MustParseAddr(c.AdvertiseIP))
}

func (c Config) bindFamily() (string, string) {
	if netip.MustParseAddr(c.BindIP).Is4() {
		return "udp4", "tcp4"
	}
	return "udp6", "tcp6"
}

func envDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
