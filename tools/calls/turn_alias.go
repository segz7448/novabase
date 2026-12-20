package calls

import (
	"net"
	"sync"
)

// The TURN allocation stays private to the nominated phone SFU. Present its
// public address to the browser and translate only ports actually held by an
// authenticated allocation. A public listener for this range is not needed.
type turnAliases struct {
	mu                   sync.RWMutex
	active               map[int]*turnAlias
	advertised, loopback net.IP
}
type turnAlias struct{ session string }

func (a *turnAliases) put(port int, session string) func() {
	record := &turnAlias{session}
	a.mu.Lock()
	a.active[port] = record
	a.mu.Unlock()
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.active[port] == record {
			delete(a.active, port)
		}
	}
}
func (a *turnAliases) get(port int) *turnAlias {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.active[port]
}

type mediaAliasConn struct {
	net.PacketConn
	aliases    *turnAliases
	publicPort int
}

// The ICE mux uses this logical port in SDP. In edge mode only the remote
// relay binds that public port. The real phone socket has an ephemeral port
// so admitted standby routes can coexist on the same phone and same family.
func (m *mediaAliasConn) LocalAddr() net.Addr {
	a := m.PacketConn.LocalAddr().(*net.UDPAddr)
	return &net.UDPAddr{IP: a.IP, Port: m.publicPort, Zone: a.Zone}
}

func (m *mediaAliasConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, source, err := m.PacketConn.ReadFrom(p)
	if u, ok := source.(*net.UDPAddr); err == nil && ok && u.IP.Equal(m.aliases.loopback) && m.aliases.get(u.Port) != nil {
		return n, &net.UDPAddr{IP: m.aliases.advertised, Port: u.Port}, nil
	}
	return n, source, err
}
func (m *mediaAliasConn) WriteTo(p []byte, peer net.Addr) (int, error) {
	if u, ok := peer.(*net.UDPAddr); ok && u.IP.Equal(m.aliases.advertised) && m.aliases.get(u.Port) != nil {
		return m.PacketConn.WriteTo(p, &net.UDPAddr{IP: m.aliases.loopback, Port: u.Port})
	}
	return m.PacketConn.WriteTo(p, peer)
}
