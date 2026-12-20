package calls

import (
	"slices"
	"testing"
	"time"

	"github.com/pion/rtp"
)

func TestCallsVP9TemporalSelectionKeepsBaseFramesAndContiguousOutput(t *testing.T) {
	p := func(seq uint16, tid byte) *rtp.Packet {
		return &rtp.Packet{Header: rtp.Header{SequenceNumber: seq, Timestamp: uint32(seq)}, Payload: []byte{0x2c, tid << 5, 0, 0xcc}}
	}
	if base, up := temporalVideo(p(1, 0)); !base || up {
		t.Fatal("base layer rejected")
	}
	if base, up := temporalVideo(p(1, 1)); base || !up {
		t.Fatal("enhancement layer not isolated")
	}
	if base, up := temporalVideo(&rtp.Packet{Payload: []byte{0x2c}}); base || up {
		t.Fatal("truncated VP9 descriptor accepted")
	}
	var b baseSequence
	var timestamps []uint32
	var output []uint16
	write := func(r *rtp.Packet) {
		timestamps = append(timestamps, r.Timestamp)
		output = append(output, r.SequenceNumber)
	}
	now := time.Now()
	for _, entry := range []*rtp.Packet{p(65534, 0), p(0, 0), p(65535, 1), p(65535, 1), p(2, 0), p(1, 1)} {
		b.add(entry, now, write)
	}
	if !slices.Equal(timestamps, []uint32{65534, 0, 2}) || !slices.Equal(output, []uint16{0, 1, 2}) {
		t.Fatalf("bad RTP ordering/layer: timestamps=%v sequence=%v", timestamps, output)
	}
	b.add(p(4, 0), now, write)
	b.add(p(5, 0), now.Add(layerWait+time.Millisecond), write)
	if !slices.Equal(output, []uint16{0, 1, 2, 3, 4}) {
		t.Fatalf("gap should drain after wait: %v", output)
	}
}
