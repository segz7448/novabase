package calls

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	quic "github.com/quic-go/quic-go"
)

const (
	edgeMedia     byte = 1
	edgeTURN      byte = 2
	partBytes          = 1000
	maxMediaBytes      = 4 * partBytes
	edgeHeader         = 27 // kind, sequence, part, total, address family, IP, port
)

type edgeDatagram struct {
	kind byte
	peer netip.AddrPort
	data []byte
}

type edgeWire struct {
	quic *quic.Conn
	next atomic.Uint32
}

func (w *edgeWire) send(p edgeDatagram) error {
	if !p.peer.IsValid() || p.peer.Port() == 0 || len(p.data) == 0 || len(p.data) > maxMediaBytes {
		return errors.New("invalid Calls relay datagram")
	}
	ip := p.peer.Addr().Unmap()
	family := byte(6)
	if ip.Is4() {
		family = 4
	}
	addr := ip.As16()
	n := uint32(w.next.Add(1))
	parts := (len(p.data) + partBytes - 1) / partBytes
	for i := 0; i < parts; i++ {
		data := p.data[i*partBytes : min(len(p.data), (i+1)*partBytes)]
		b := make([]byte, edgeHeader+len(data))
		b[0], b[5], b[6], b[7] = p.kind, byte(i), byte(parts), family
		binary.BigEndian.PutUint32(b[1:5], n)
		copy(b[8:24], addr[:])
		binary.BigEndian.PutUint16(b[24:26], p.peer.Port())
		copy(b[edgeHeader:], data)
		if err := w.quic.SendDatagram(b); err != nil {
			return err
		}
	}
	return nil
}

type partialDatagram struct {
	kind  byte
	peer  netip.AddrPort
	until time.Time
	parts [][]byte
	count int
}

// Only authenticated QUIC endpoints can supply fragments. Still bound the
// queue, payload and expiry so an impaired or misconfigured edge cannot grow RAM.
func (w *edgeWire) read(ctx context.Context, receive func(edgeDatagram)) error {
	partial := make(map[uint32]*partialDatagram)
	for {
		b, err := w.quic.ReceiveDatagram(ctx)
		if err != nil {
			return err
		}
		if len(b) <= edgeHeader || len(b) > edgeHeader+partBytes || b[0] != edgeMedia && b[0] != edgeTURN || b[7] != 4 && b[7] != 6 || b[26] != 0 {
			continue
		}
		part, total := int(b[5]), int(b[6])
		if total < 1 || total > maxMediaBytes/partBytes || part >= total || part != total-1 && len(b) != edgeHeader+partBytes {
			continue
		}
		ip := netip.AddrFrom16([16]byte(b[8:24])).Unmap()
		peer := netip.AddrPortFrom(ip, binary.BigEndian.Uint16(b[24:26]))
		if ip.Is4() != (b[7] == 4) || peer.Port() == 0 {
			continue
		}
		if total == 1 {
			receive(edgeDatagram{b[0], peer, b[edgeHeader:]})
			continue
		}
		now := time.Now()
		seq := binary.BigEndian.Uint32(b[1:5])
		record := partial[seq]
		if record == nil {
			if len(partial) >= 256 {
				for k, p := range partial {
					if !now.Before(p.until) {
						delete(partial, k)
					}
				}
				if len(partial) >= 256 {
					continue
				}
			}
			record = &partialDatagram{b[0], peer, now.Add(750 * time.Millisecond), make([][]byte, total), 0}
			partial[seq] = record
		}
		if !now.Before(record.until) {
			delete(partial, seq)
			continue
		}
		if record.kind != b[0] || record.peer != peer || len(record.parts) != total || record.parts[part] != nil {
			continue
		}
		record.parts[part] = b[edgeHeader:]
		record.count++
		if record.count == total {
			data := make([]byte, 0, total*partBytes)
			for _, p := range record.parts {
				data = append(data, p...)
			}
			delete(partial, seq)
			receive(edgeDatagram{record.kind, record.peer, data})
		}
	}
}

// edgePacketConn keeps the phone-side socket local while exposing recovered
// client addresses to ICE/TURN. It never routes local allocation traffic out.
// Closed and deadline state are local; one listener cannot close the edge tunnel.
type edgePacketConn struct {
	localPeer func(*net.UDPAddr) bool
	kind      byte
	local     net.PacketConn
	send      func(edgeDatagram) error
	input     chan edgeDatagram
	done      chan struct{}
	closed    sync.Once
	rdMu      sync.Mutex
	rd        time.Time
	rdChange  chan struct{}
	wd        time.Time
}

func newEdgePacketConn(kind byte, local net.PacketConn, send func(edgeDatagram) error) *edgePacketConn {
	c := &edgePacketConn{kind: kind, local: local, send: send, input: make(chan edgeDatagram, 64), done: make(chan struct{}), rdChange: make(chan struct{})}
	if kind == edgeMedia {
		go func() {
			b := make([]byte, maxMediaBytes+1)
			for {
				n, a, err := local.ReadFrom(b)
				if err != nil {
					return
				}
				if u, ok := a.(*net.UDPAddr); ok && u.IP.IsLoopback() && n <= maxMediaBytes {
					c.deliver(edgeDatagram{kind, u.AddrPort(), append([]byte(nil), b[:n]...)})
				}
			}
		}()
	}
	return c
}

func (c *edgePacketConn) deliver(p edgeDatagram) {
	select {
	case <-c.done:
		return
	default:
	}
	select {
	case c.input <- p:
	default:
	} // No unbounded media buffering.
}

func (c *edgePacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		c.rdMu.Lock()
		deadline, changed := c.rd, c.rdChange
		c.rdMu.Unlock()
		var timer *time.Timer
		var timeout <-chan time.Time
		if !deadline.IsZero() {
			if !time.Now().Before(deadline) {
				return 0, nil, &net.OpError{Op: "read", Net: "udp", Err: context.DeadlineExceeded}
			}
			timer = time.NewTimer(time.Until(deadline))
			timeout = timer.C
		}
		select {
		case <-c.done:
			if timer != nil {
				timer.Stop()
			}
			return 0, nil, net.ErrClosed
		case <-changed:
			if timer != nil {
				timer.Stop()
			}
			continue
		case <-timeout:
			return 0, nil, &net.OpError{Op: "read", Net: "udp", Err: context.DeadlineExceeded}
		case p := <-c.input:
			if timer != nil {
				timer.Stop()
			}
			return copy(b, p.data), net.UDPAddrFromAddrPort(p.peer), nil
		}
	}
}

func (c *edgePacketConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	select {
	case <-c.done:
		return 0, net.ErrClosed
	default:
	}
	c.rdMu.Lock()
	expired := !c.wd.IsZero() && !time.Now().Before(c.wd)
	c.rdMu.Unlock()
	if expired {
		return 0, &net.OpError{Op: "write", Net: "udp", Err: context.DeadlineExceeded}
	}
	u, ok := addr.(*net.UDPAddr)
	if !ok {
		return 0, errors.New("Calls relay requires a UDP peer")
	}
	if c.localPeer != nil && c.localPeer(u) {
		return c.local.WriteTo(b, addr)
	}
	if err := c.send(edgeDatagram{c.kind, u.AddrPort(), b}); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (c *edgePacketConn) LocalAddr() net.Addr { return c.local.LocalAddr() }
func (c *edgePacketConn) Close() error {
	c.closed.Do(func() { close(c.done); _ = c.local.Close() })
	return nil
}
func (c *edgePacketConn) SetReadDeadline(d time.Time) error {
	c.rdMu.Lock()
	defer c.rdMu.Unlock()
	c.rd = d
	close(c.rdChange)
	c.rdChange = make(chan struct{})
	return nil
}
func (c *edgePacketConn) SetWriteDeadline(d time.Time) error {
	c.rdMu.Lock()
	c.wd = d
	c.rdMu.Unlock()
	return nil
}
func (c *edgePacketConn) SetDeadline(d time.Time) error {
	_ = c.SetReadDeadline(d)
	return c.SetWriteDeadline(d)
}
