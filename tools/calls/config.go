// Package calls implements the native, single-node NovaBase audio/video service.
package calls

import (
	"fmt"
	"net"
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
// BindIP and AdvertiseIP are numeric IPv4 addresses; TURNHost may be a DNS name.
// TLS is optional but both certificate and key must be supplied together.
type Config struct {
	BindIP, AdvertiseIP     string
	MediaPort               int
	TURNHost                string
	TURNPort, TURNtlsPort   int
	TLSCertFile, TLSKeyFile string
	RelayMin, RelayMax      int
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
	c := &Config{
		BindIP:      envDefault("NOVABASE_CALLS_BIND_IP", "127.0.0.1"),
		AdvertiseIP: os.Getenv("NOVABASE_CALLS_ADVERTISE_IP"),
		TURNHost:    os.Getenv("NOVABASE_CALLS_TURN_HOST"),
		TLSCertFile: os.Getenv("NOVABASE_CALLS_TURN_CERT"),
		TLSKeyFile:  os.Getenv("NOVABASE_CALLS_TURN_KEY"),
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
	return c, nil
}

var hostPattern = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9.-]{0,251}[a-zA-Z0-9])?$`)

func (c *Config) validate() error {
	if !usableIPv4(c.BindIP) {
		return fmt.Errorf("calls bind address must be a specific local IPv4 address; wildcard addresses are not accepted")
	}
	if c.AdvertiseIP == "" {
		c.AdvertiseIP = c.BindIP
	}
	if !usableIPv4(c.AdvertiseIP) {
		return fmt.Errorf("calls advertise address must be usable numeric IPv4")
	}
	if c.TURNHost == "" {
		c.TURNHost = c.AdvertiseIP
	}
	if !hostPattern.MatchString(c.TURNHost) || strings.Contains(c.TURNHost, "..") {
		return fmt.Errorf("calls TURN host must be a DNS name or IPv4 address without a port")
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
	return nil
}

func usableIPv4(s string) bool {
	ip := net.ParseIP(s)
	return ip.To4() != nil && !strings.Contains(s, ":") && (ip.IsGlobalUnicast() || ip.IsLoopback())
}

func envDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
