package calls

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxAlternateEdges = 2

// AlternateEdge is operator-provisioned until a relay-role directory
// contract is unavailable. The ordered list defines priority. Every endpoint
// authenticates independently and must return its own public UDP probes.
// Optional ports inherit from the primary; an explicit 0 disables TURN.
type AlternateEdge struct {
	Address     string `json:"address"`
	Identity    string `json:"identity"`
	MediaPort   *int   `json:"mediaPort,omitempty"`
	TURNPort    *int   `json:"turnPort,omitempty"`
	TURNTLSPort *int   `json:"turnsPort,omitempty"`
	TURNHost    string `json:"turnHost,omitempty"`
	TURNCert    string `json:"turnCert,omitempty"`
	TURNKey     string `json:"turnKey,omitempty"`
}

func loadAlternateEdges(path string) ([]AlternateEdge, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const capBytes = 16 << 10
	body, err := io.ReadAll(io.LimitReader(f, capBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > capBytes {
		return nil, errors.New("Calls alternate relay configuration exceeds 16 KiB")
	}
	d := json.NewDecoder(strings.NewReader(string(body)))
	d.DisallowUnknownFields()
	var routes []AlternateEdge
	if err = d.Decode(&routes); err != nil {
		return nil, err
	}
	if err = d.Decode(new(any)); err != io.EOF {
		return nil, errors.New("Calls alternate relay configuration needs one JSON array")
	}
	if len(routes) == 0 || len(routes) > maxAlternateEdges {
		return nil, fmt.Errorf("Calls needs 1 to %d alternates when a relay file is set", maxAlternateEdges)
	}
	return routes, nil
}

func (c Config) routeConfigs() ([]Config, error) {
	alts := c.AlternateEdges
	c.AlternateEdges = nil
	if len(alts) > maxAlternateEdges || len(alts) > 0 && c.Edge == nil {
		return nil, errors.New("Calls alternates require a primary relay and at most two additional routes")
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	out := []Config{c}
	if len(alts) == 0 {
		return out, nil
	}
	primaryKey, err := edgeKey(c.Edge.Address, c.Edge.Name)
	if err != nil {
		return nil, err
	}
	primaryHost, _, _ := net.SplitHostPort(primaryKey)
	peers := map[string]bool{primaryHost: true}
	dns := map[string]bool{strings.ToLower(c.Edge.Name): true}
	for _, x := range alts {
		key, err := edgeKey(x.Address, x.Identity)
		if err != nil {
			return nil, err
		}
		host, _, _ := net.SplitHostPort(key)
		if peers[host] || dns[strings.ToLower(x.Identity)] {
			return nil, errors.New("Calls relay identities and public ingress addresses must be different")
		}
		peers[host] = true
		dns[strings.ToLower(x.Identity)] = true
		ip, _ := specificIP(host)
		a := c
		a.AdvertiseIP = ip.String()
		if ip.Is4() {
			a.BindIP = "127.0.0.1"
		} else {
			a.BindIP = "::1"
		}
		e := *c.Edge
		e.Address, e.Name = key, x.Identity
		a.Edge = &e
		if x.MediaPort != nil {
			a.MediaPort = *x.MediaPort
		}
		if x.TURNPort != nil {
			a.TURNPort = *x.TURNPort
		}
		if x.TURNTLSPort != nil {
			a.TURNtlsPort = *x.TURNTLSPort
		}
		a.TURNHost = x.TURNHost
		if a.TURNtlsPort == 0 {
			a.TLSCertFile, a.TLSKeyFile = "", ""
		} else if x.TURNCert != "" || x.TURNKey != "" {
			if x.TURNCert == "" || x.TURNKey == "" {
				return nil, errors.New("alternate TURN TLS requires both certificate and key")
			}
			a.TLSCertFile, a.TLSKeyFile = x.TURNCert, x.TURNKey
		}
		if a.TLSCertFile != "" && a.TURNHost == "" {
			return nil, errors.New("alternate TURN TLS needs its own certified public hostname")
		}
		if err := a.validate(); err != nil {
			return nil, fmt.Errorf("invalid alternate Calls relay configuration: %w", err)
		}
		out = append(out, a)
	}
	return out, nil
}

func edgeKey(address, identity string) (string, error) {
	host, port, err := net.SplitHostPort(address)
	ip, ok := specificIP(host)
	if err != nil || !ok || identity == "" || !hostPattern.MatchString(identity) {
		return "", errors.New("invalid Calls relay endpoint or exact role identity")
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return "", errors.New("invalid Calls relay QUIC port")
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(p)), nil
}

type RelayRouteStatus struct {
	Identity        string `json:"identity"`
	Selected        bool   `json:"selected"`
	Healthy         bool   `json:"healthy"`
	Region          string `json:"region,omitempty"`
	ActiveEndpoints int    `json:"activeEndpoints"`
	Capacity        int    `json:"capacity"`
}
type PoolStatus struct {
	MediaAddresses []string           `json:"mediaAddresses,omitempty"`
	AuditDropped   uint64             `json:"auditDropped"`
	Guard          GuardStatus        `json:"guard"`
	MediaAddress   string             `json:"mediaAddress"`
	RouteState     string             `json:"routeState"`
	Stats          Stats              `json:"stats"`
	Routes         []RelayRouteStatus `json:"routes,omitempty"`
	Generation     uint64             `json:"generation"`
}

// Pool owns exactly one session generation that browsers can join. It keeps
// separately authenticated, bounded standby links warm, not duplicate tenant
// media. Never split one room's participants over separate in-memory SFUs.
// Losing the selected route invalidates its sessions and TURN grants; an
// authorized SDK joins the same SQLite room anew on the selected standby.
type Pool struct {
	audit        chan AuditEvent
	auditDropped uint64
	lastHealth   map[*Server]bool
	guard        *nodeGuard
	mu           sync.Mutex
	servers      []*Server
	active       int
	generation   uint64
	closed       bool
	wake         chan struct{}
	cancel       context.CancelFunc
	monitorDone  chan struct{}
}

func NewPool(config Config) (*Pool, error) {
	routes, err := config.routeConfigs()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	guard := newGuard(config.DeviceGuard)
	guard.sample(time.Now())
	p := &Pool{audit: make(chan AuditEvent, 128), lastHealth: make(map[*Server]bool), guard: guard, active: -1, wake: make(chan struct{}, 1), cancel: cancel, monitorDone: make(chan struct{})}
	for _, cfg := range routes {
		cfg.nodeGuard = guard
		cfg.edgeNotice = func() {
			select {
			case p.wake <- struct{}{}:
			default:
			}
		}
		s, err := New(cfg)
		if err != nil {
			cancel()
			for _, old := range p.servers {
				old.Close()
			}
			return nil, err
		}
		p.servers = append(p.servers, s)
	}
	if len(p.servers) == 1 {
		p.active = 0
		p.generation = 1
	}
	go func() {
		defer close(p.monitorDone)
		for {
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
				p.mu.Lock()
				p.selectLocked()
				p.mu.Unlock()
			}
		}
	}()
	go guard.run(ctx, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.closed {
			return
		}
		for _, server := range p.servers {
			server.publishGuardChange()
		}
	})
	return p, nil
}

func (p *Pool) selectLocked() {
	if p.closed {
		return
	}
	for _, r := range p.servers {
		if r.edge != nil {
			_, up := r.edge.status()
			if up == p.lastHealth[r] {
				continue
			}
			p.lastHealth[r] = up
			kind := "relay_unavailable"
			if up {
				kind = "relay_verified"
			}
			p.recordLocked(kind, r.cfg.Edge.Name)
		}
	}
	if len(p.servers) < 2 {
		return
	}
	old := p.active
	if old >= 0 {
		if _, ok := p.servers[old].edge.status(); ok {
			return
		}
	}
	next := -1
	for i, s := range p.servers {
		a, ok := s.edge.status()
		if ok && a.Active < a.Capacity {
			next = i
			break
		}
	}
	if old == next {
		return
	}
	if old >= 0 {
		p.servers[old].ResetSessions()
		p.recordLocked("relay_retired", p.servers[old].cfg.Edge.Name)
	}
	p.active = next
	p.generation++
	if next >= 0 {
		p.recordLocked("relay_selected", p.servers[next].cfg.Edge.Name)
	}
}

// Selected returns the current call server. When all edge routes are down it
// returns the first (empty) server for expired-session lookups. New joins must
// pass Join so they cannot race the generation selection or enter a dead route.
func (p *Pool) Selected() *Server {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.selectLocked()
	return p.serverLocked()
}

func (p *Pool) serverLocked() *Server {
	if p.active >= 0 {
		return p.servers[p.active]
	}
	return p.servers[0]
}

func (p *Pool) Join(room, owner, name string, single bool) (Ticket, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.selectLocked()
	if p.closed {
		return Ticket{}, ErrMediaUnavailable
	}
	if p.active < 0 {
		return Ticket{}, ErrMediaUnavailable
	}
	s := p.servers[p.active]
	if s.edge != nil {
		a, ok := s.edge.status()
		if !ok {
			return Ticket{}, ErrMediaUnavailable
		}
		if a.Active >= a.Capacity {
			return Ticket{}, ErrCapacity
		}
	}
	if single {
		return s.JoinSingle(room, owner, name)
	}
	return s.Join(room, owner, name)
}

func (p *Pool) Evict(room string, keep map[string]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.servers {
		s.Evict(room, keep)
	}
}
func (p *Pool) EvictIdentity(collection, owner string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.servers {
		s.EvictIdentity(collection, owner)
	}
}

func (p *Pool) Status() PoolStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.selectLocked()
	s := p.serverLocked()
	status := PoolStatus{AuditDropped: p.auditDropped, Guard: p.guard.status(), MediaAddress: s.MediaAddress(), MediaAddresses: s.MediaAddresses(), RouteState: s.RouteState(), Stats: s.Stats(), Generation: p.generation}
	if p.active < 0 {
		status.MediaAddress = ""
		status.MediaAddresses = nil
		status.RouteState = "edge_unavailable"
	}
	for i, r := range p.servers {
		if r.edge == nil {
			continue
		}
		a, healthy := r.edge.status()
		status.Routes = append(status.Routes, RelayRouteStatus{r.cfg.Edge.Name, i == p.active, healthy, a.Region, a.Active, a.Capacity})
	}
	return status
}
func (p *Pool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.cancel()
	p.mu.Unlock()
	<-p.monitorDone
	for _, s := range p.servers {
		s.Close()
	}
}
