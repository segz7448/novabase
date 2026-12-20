package calls

import (
	"time"

	"github.com/pion/rtp"
	rtpcodecs "github.com/pion/rtp/codecs"
)

const (
	layerWindow = 16
	layerWait   = 24 * time.Millisecond
)

// temporalVideo uses the existing VP9 RTP parser. For L1T2, temporal layer 0
// decodes independently of layer 1. The full track remains unchanged. The
// base track has an independent sequence space so intentional omissions do not
// become downstream loss or trigger useless NACK retries.
func temporalVideo(packet *rtp.Packet) (base, enhancement bool) {
	var header rtpcodecs.VP9Packet
	if _, err := header.Unmarshal(packet.Payload); err != nil {
		return false, false
	}
	if !header.L {
		return true, false
	}
	return header.SID == 0 && header.TID == 0, header.SID != 0 || header.TID != 0
}

// baseSequence reorders a fixed-size window. Real gaps wait briefly, then the
// independently filtered sequence advances rather than buffering on the phone.
// Incoming packet payloads are never retained for longer than this small window
// while an active stream is being forwarded.
type baseSequence struct {
	next, output uint16
	started      bool
	waitSince    time.Time
	pending      [layerWindow]*rtp.Packet
}

func (b *baseSequence) clearPending() {
	clear(b.pending[:])
	b.waitSince = time.Time{}
	b.started = false
}
func (b *baseSequence) add(p *rtp.Packet, now time.Time, write func(*rtp.Packet)) {
	seq := p.SequenceNumber
	if !b.started {
		b.started = true
		b.next = seq
	}
	delta := int16(seq - b.next)
	if delta < 0 {
		return
	}
	if delta >= layerWindow {
		for i := 0; i < layerWindow; i++ {
			n := b.next + uint16(i)
			q := b.pending[n%layerWindow]
			if q != nil && q.SequenceNumber == n {
				b.emit(q, write)
			}
		}
		clear(b.pending[:])
		b.next = seq
		b.waitSince = time.Time{}
	}
	b.pending[seq%layerWindow] = p
	for i := 0; i < layerWindow; i++ {
		if q := b.pending[b.next%layerWindow]; q != nil && q.SequenceNumber == b.next {
			b.pending[b.next%layerWindow] = nil
			b.emit(q, write)
			b.next++
			b.waitSince = time.Time{}
			continue
		}
		nearest := -1
		for j := 1; j < layerWindow; j++ {
			n := b.next + uint16(j)
			q := b.pending[n%layerWindow]
			if q != nil && q.SequenceNumber == n {
				nearest = j
				break
			}
		}
		if nearest < 0 {
			b.waitSince = time.Time{}
			break
		}
		if b.waitSince.IsZero() {
			b.waitSince = now
			break
		}
		if now.Sub(b.waitSince) < layerWait {
			break
		}
		b.next += uint16(nearest)
	}
}
func (b *baseSequence) emit(packet *rtp.Packet, write func(*rtp.Packet)) {
	isBase, _ := temporalVideo(packet)
	if !isBase {
		return
	}
	p := *packet
	p.SequenceNumber = b.output
	b.output++
	write(&p)
}
