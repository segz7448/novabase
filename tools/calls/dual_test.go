package calls

import (
	"bytes"
	"context"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/rtp"
	"github.com/pion/turn/v5"
	"github.com/pion/webrtc/v4"
)

func TestCallsDualStackDirectMovesRTPAcrossAddressFamilies(t *testing.T) {
	probe, e := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6loopback})
	if e != nil {
		t.Skipf("IPv6 unavailable: %v", e)
	}
	_ = probe.Close()
	s, e := New(Config{BindIP: "127.0.0.1", BindIPv6: "::1", LocalDevelopment: true, RelayMin: 24000, RelayMax: 24127})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if len(s.MediaAddresses()) != 2 {
		t.Fatal(s.MediaAddresses())
	}
	makeClient := func(ip net.IP, network webrtc.NetworkType) *webrtc.PeerConnection {
		var setting webrtc.SettingEngine
		setting.SetNet(newMediaNetwork(ip))
		setting.SetNetworkTypes([]webrtc.NetworkType{network})
		setting.SetIncludeLoopbackCandidate(true)
		// Pion's interface enumeration intentionally skips some special IPv6
		// addresses. Feed this fixture's explicitly bound ::1 socket to ICE.
		socket, e := net.ListenUDP(network.String(), &net.UDPAddr{IP: ip})
		if e != nil {
			t.Fatal(e)
		}
		mux := webrtc.NewICEUDPMux(nil, socket)
		t.Cleanup(func() { _ = mux.Close() })
		setting.SetICEUDPMux(mux)
		setting.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
		pc, e := webrtc.NewAPI(webrtc.WithSettingEngine(setting)).NewPeerConnection(webrtc.Configuration{})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = pc.Close() })
		return pc
	}
	publisher := makeClient(net.IPv4(127, 0, 0, 1), webrtc.NetworkTypeUDP4)
	viewer := makeClient(net.IPv6loopback, webrtc.NetworkTypeUDP6)
	out, e := webrtc.NewTrackLocalStaticRTP(codecs[webrtc.RTPCodecTypeAudio].RTPCodecCapability, "audio", "v4-sender")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = publisher.AddTransceiverFromTrack(out, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); e != nil {
		t.Fatal(e)
	}
	if _, e = viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); e != nil {
		t.Fatal(e)
	}
	got := make(chan []byte, 1)
	viewer.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		p, _, e := track.ReadRTP()
		if e == nil {
			got <- p.Payload
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	offer := func(pc *webrtc.PeerConnection) string {
		d, e := pc.CreateOffer(nil)
		if e != nil {
			t.Fatal(e)
		}
		wait := webrtc.GatheringCompletePromise(pc)
		if e = pc.SetLocalDescription(d); e != nil {
			t.Fatal(e)
		}
		select {
		case <-wait:
			return pc.LocalDescription().SDP
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return ""
		}
	}
	userA, _ := s.Join("dual", "users:a", "A")
	userB, _ := s.Join("dual", "users:b", "B")
	a, e := s.Publish(ctx, "dual", "users:a", userA.ID, offer(publisher))
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(a.SDP, " 127.0.0.1 ") || !strings.Contains(a.SDP, " ::1 ") {
		t.Fatalf("missing one ICE family in dual-stack answer:\n%s", a.SDP)
	}
	if e = publisher.SetRemoteDescription(a); e != nil {
		t.Fatal(e)
	}
	payload := []byte{0xf8, 0xff, 0xfe}
	go func() {
		n := uint16(0)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				n++
				_ = out.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: n, Timestamp: uint32(n) * 960}, Payload: payload})
			}
		}
	}()
	var publishID string
	for ctx.Err() == nil && publishID == "" {
		rows, e := s.Roster("dual", "users:b", userB.ID)
		if e != nil {
			t.Fatal(e)
		}
		for _, r := range rows {
			if r.ID == userA.ID {
				publishID = r.Publication
			}
		}
		if publishID == "" {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if publishID == "" {
		t.Fatal("IPv4 audio did not reach dual-stack SFU")
	}
	a, e = s.Subscribe(ctx, "dual", "users:b", userB.ID, userA.ID, publishID, offer(viewer), "full")
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(a.SDP, " ::1 ") {
		t.Fatal("IPv6 receiving path not advertised")
	}
	if e = viewer.SetRemoteDescription(a); e != nil {
		t.Fatal(e)
	}
	select {
	case b := <-got:
		if !bytes.Equal(b, payload) {
			t.Fatalf("cross-family RTP did not preserve payload: %x", b)
		}
	case <-ctx.Done():
		t.Fatal("no cross-family RTP reached IPv6 viewer")
	}
	t.Log("Opus RTP from an IPv4-only peer was forwarded to an IPv6-only peer in the same NovaBase room")
}

func TestCallsDualStackUsesIPv6TURNPrivateAllocation(t *testing.T) {
	probe, e := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6loopback})
	if e != nil {
		t.Skipf("IPv6 unavailable: %v", e)
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	_ = probe.Close()
	s, e := New(Config{BindIP: "127.0.0.1", BindIPv6: "::1", TURNPort: port, LocalDevelopment: true, RelayMin: 24000, RelayMax: 24127})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	tic, e := s.Join("room", "users:tester", "Test")
	if e != nil {
		t.Fatal(e)
	}
	addr := net.JoinHostPort("::1", strconv.Itoa(port))
	if len(tic.ICEServers) != 1 || !slices.Contains(tic.ICEServers[0].URLs, "turn:"+addr+"?transport=udp") {
		t.Fatalf("IPv6 TURN missing: %+v", tic.ICEServers)
	}
	pc, e := net.ListenPacket("udp6", "[::1]:0")
	if e != nil {
		t.Fatal(e)
	}
	defer pc.Close()
	client, e := turn.NewClient(&turn.ClientConfig{TURNServerAddr: addr, Username: tic.ICEServers[0].Username, Password: tic.ICEServers[0].Credential.(string), Conn: pc, RTO: 25 * time.Millisecond})
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close()
	if e = client.Listen(); e != nil {
		t.Fatal(e)
	}
	relayed, e := client.Allocate()
	if e != nil {
		t.Fatal(e)
	}
	defer relayed.Close()
	if address, ok := relayed.LocalAddr().(*net.UDPAddr); !ok || !address.IP.Equal(net.IPv6loopback) {
		t.Fatalf("IPv6 browser-facing allocation returned %v", relayed.LocalAddr())
	}
	t.Log("same Calls server advertised and authenticated a TURN UDP allocation over IPv6")
}
