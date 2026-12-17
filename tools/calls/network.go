package calls

import (
	"fmt"
	"net"

	piontransport "github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
)

// Browser calls expose exactly the explicitly bound IPv4 interface. Pion's
// default discovery enumerates system interfaces, which Android may restrict.
// Network operations still use the standard library; this is not a virtual socket.
type mediaNetwork struct {
	stdnet.Net
	local *piontransport.Interface
}

func newMediaNetwork(ip net.IP) *mediaNetwork {
	flags := net.FlagUp
	if ip.IsLoopback() {
		flags |= net.FlagLoopback
	}
	local := piontransport.NewInterface(net.Interface{Index: 1, Name: "nova-calls", Flags: flags, MTU: 1500})
	local.AddAddress(&net.IPNet{IP: ip.To4(), Mask: net.CIDRMask(32, 32)})
	return &mediaNetwork{local: local}
}

func (n *mediaNetwork) Interfaces() ([]*piontransport.Interface, error) {
	return []*piontransport.Interface{n.local}, nil
}

func (n *mediaNetwork) InterfaceByIndex(index int) (*piontransport.Interface, error) {
	if n.local.Index == index {
		return n.local, nil
	}
	return nil, fmt.Errorf("%w: %d", piontransport.ErrInterfaceNotFound, index)
}

func (n *mediaNetwork) InterfaceByName(name string) (*piontransport.Interface, error) {
	if n.local.Name == name {
		return n.local, nil
	}
	return nil, fmt.Errorf("%w: %q", piontransport.ErrInterfaceNotFound, name)
}

func (*mediaNetwork) UpdateInterfaces() error { return nil }
