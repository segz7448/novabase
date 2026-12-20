package calls

import (
	"fmt"
	"net"

	piontransport "github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
)

// Browser calls expose exactly the explicitly bound IP interface. Pion's
// default discovery enumerates system interfaces, which Android may restrict.
// Network operations still use the standard library; this is not a virtual socket.
type mediaNetwork struct {
	stdnet.Net
	local []*piontransport.Interface
}

func newMediaNetwork(ips ...net.IP) *mediaNetwork {
	n := &mediaNetwork{}
	for i, ip := range ips {
		flags := net.FlagUp
		if ip.IsLoopback() {
			flags |= net.FlagLoopback
		}
		local := piontransport.NewInterface(net.Interface{Index: i + 1, Name: fmt.Sprintf("nova-calls-%d", i+1), Flags: flags, MTU: 1500})
		bits := 128
		if v4 := ip.To4(); v4 != nil {
			ip, bits = v4, 32
		}
		local.AddAddress(&net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
		n.local = append(n.local, local)
	}
	return n
}

func (n *mediaNetwork) Interfaces() ([]*piontransport.Interface, error) { return n.local, nil }

func (n *mediaNetwork) InterfaceByIndex(index int) (*piontransport.Interface, error) {
	for _, i := range n.local {
		if i.Index == index {
			return i, nil
		}
	}
	return nil, fmt.Errorf("%w: %d", piontransport.ErrInterfaceNotFound, index)
}

func (n *mediaNetwork) InterfaceByName(name string) (*piontransport.Interface, error) {
	for _, i := range n.local {
		if i.Name == name {
			return i, nil
		}
	}
	return nil, fmt.Errorf("%w: %q", piontransport.ErrInterfaceNotFound, name)
}

func (*mediaNetwork) UpdateInterfaces() error { return nil }
