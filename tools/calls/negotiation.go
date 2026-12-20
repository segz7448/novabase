package calls

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
	"golang.org/x/time/rate"
)

const maxOfferBytes = 48 << 10

func (s *Server) Publish(ctx context.Context, room, owner, id, offer string) (webrtc.SessionDescription, error) {
	clean, kinds, err := s.cleanOffer(offer, "sendonly", id)
	if err != nil {
		return webrtc.SessionDescription{}, err
	}
	pub := &publication{id: randomID(12), tracks: make(map[webrtc.RTPCodecType]*webrtc.TrackLocalStaticRTP), active: make(map[webrtc.RTPCodecType]bool), wanted: make(map[webrtc.RTPCodecType]bool)}
	for _, kind := range kinds {
		pub.wanted[kind] = true
	}
	s.mu.Lock()
	p, err := s.authLocked(room, owner, id)
	if err != nil {
		s.mu.Unlock()
		return webrtc.SessionDescription{}, err
	}
	if time.Since(p.pubAttempt) < time.Second || p.pub != nil && !p.pub.ready {
		s.mu.Unlock()
		return webrtc.SessionDescription{}, ErrBusy
	}
	if p.pub == nil && (s.transports >= maxTransports || s.collectionTransportCountLocked(owner) >= s.cfg.CollectionTransports) {
		s.mu.Unlock()
		return webrtc.SessionDescription{}, ErrCapacity
	}
	peers := s.dropPublicationLocked(p, nil)
	p.pub, p.pubAttempt = pub, time.Now()
	s.transports++
	s.mu.Unlock()
	closePeers(peers)

	pc, err := s.newPeer()
	if err == nil {
		pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) { s.forward(p, pub, remote) })
		pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
			if state == webrtc.PeerConnectionStateFailed {
				s.endPublication(p, pub)
			}
		})
		s.mu.Lock()
		if p.pub != pub {
			err = ErrMissing
		} else {
			pub.pc = pc
		}
		s.mu.Unlock()
	}
	if err != nil {
		if pc != nil {
			_ = pc.Close()
		}
		s.endPublication(p, pub)
		return webrtc.SessionDescription{}, err
	}
	answer, err := s.answerOffer(ctx, pc, clean)
	if err == nil {
		s.mu.Lock()
		if p.pub == pub {
			pub.ready = true
		} else {
			err = ErrMissing
		}
		s.mu.Unlock()
	}
	if err != nil {
		s.endPublication(p, pub)
	}
	return answer, err
}

func (s *Server) Unpublish(room, owner, id string) error {
	s.mu.Lock()
	p, err := s.authLocked(room, owner, id)
	var peers []*webrtc.PeerConnection
	if err == nil {
		peers = s.dropPublicationLocked(p, nil)
	}
	s.mu.Unlock()
	closePeers(peers)
	return err
}

func (s *Server) endPublication(p *session, pub *publication) {
	s.mu.Lock()
	var peers []*webrtc.PeerConnection
	if p.pub == pub {
		peers = s.dropPublicationLocked(p, nil)
	}
	s.mu.Unlock()
	closePeers(peers)
}

func (s *Server) Subscribe(ctx context.Context, room, owner, id, source, publicationID, offer, quality string) (webrtc.SessionDescription, error) {
	if quality != "" && quality != "full" && quality != "base" && quality != "audio" {
		return webrtc.SessionDescription{}, ErrOffer
	}
	clean, kinds, err := s.cleanOffer(offer, "recvonly", id)
	if err != nil {
		return webrtc.SessionDescription{}, err
	}
	s.mu.Lock()
	p, err := s.authLocked(room, owner, id)
	if err != nil {
		s.mu.Unlock()
		return webrtc.SessionDescription{}, err
	}
	other := s.sessions[source]
	if other == nil || other == p || other.room != room || time.Now().After(other.expires) || other.pub == nil || !other.pub.ready || other.pub.id != publicationID {
		s.mu.Unlock()
		return webrtc.SessionDescription{}, ErrMissing
	}
	pub := other.pub
	tracks := make(map[webrtc.RTPCodecType]*webrtc.TrackLocalStaticRTP, len(pub.tracks))
	for k, v := range pub.tracks {
		tracks[k] = v
	}
	if quality == "base" && pub.baseVideo != nil {
		tracks[webrtc.RTPCodecTypeVideo] = pub.baseVideo
	}
	if quality == "audio" {
		delete(tracks, webrtc.RTPCodecTypeVideo)
	}
	var peers []*webrtc.PeerConnection
	prev := p.subs[source]
	if prev != nil {
		if !prev.ready || time.Since(prev.attempt) < time.Second {
			s.mu.Unlock()
			return webrtc.SessionDescription{}, ErrBusy
		}
		peers = s.dropTransportLocked(prev.transport, nil)
	} else if s.transports >= maxTransports || s.collectionTransportCountLocked(owner) >= s.cfg.CollectionTransports {
		s.mu.Unlock()
		return webrtc.SessionDescription{}, ErrCapacity
	}
	sub := &subscription{attempt: time.Now()}
	p.subs[source] = sub
	s.transports++
	s.mu.Unlock()
	closePeers(peers)

	pc, err := s.newPeer()
	if err == nil {
		pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
			switch state {
			case webrtc.PeerConnectionStateConnected:
				s.requestKeyframe(other, pub)
			case webrtc.PeerConnectionStateFailed:
				s.endSubscription(p, source, sub)
			}
		})
		s.mu.Lock()
		if p.subs[source] != sub {
			err = ErrMissing
		} else {
			sub.pc = pc
		}
		s.mu.Unlock()
	}
	if err != nil {
		if pc != nil {
			_ = pc.Close()
		}
		s.endSubscription(p, source, sub)
		return webrtc.SessionDescription{}, err
	}
	matched := 0
	for _, kind := range kinds {
		track := tracks[kind]
		if track == nil {
			continue
		}
		sender, addErr := pc.AddTrack(track)
		if addErr != nil {
			s.endSubscription(p, source, sub)
			return webrtc.SessionDescription{}, addErr
		}
		matched++
		go func() {
			for {
				packets, _, err := sender.ReadRTCP()
				if err != nil {
					return
				}
				if kind != webrtc.RTPCodecTypeVideo {
					continue
				}
				for _, packet := range packets {
					switch packet.(type) {
					case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
						s.requestKeyframe(other, pub)
					}
				}
			}
		}()
	}
	if matched == 0 {
		s.endSubscription(p, source, sub)
		return webrtc.SessionDescription{}, ErrOffer
	}
	answer, err := s.answerOffer(ctx, pc, clean)
	if err == nil {
		s.mu.Lock()
		if p.subs[source] == sub {
			sub.ready = true
		} else {
			err = ErrMissing
		}
		s.mu.Unlock()
	}
	if err != nil {
		s.endSubscription(p, source, sub)
	}
	return answer, err
}

func (s *Server) endSubscription(p *session, source string, sub *subscription) {
	s.mu.Lock()
	var peers []*webrtc.PeerConnection
	if p.subs[source] == sub {
		delete(p.subs, source)
		peers = s.dropTransportLocked(sub.transport, nil)
	}
	s.mu.Unlock()
	closePeers(peers)
}

func (s *Server) Unsubscribe(room, owner, id, source string) error {
	s.mu.Lock()
	p, err := s.authLocked(room, owner, id)
	var peers []*webrtc.PeerConnection
	if err == nil {
		if sub := p.subs[source]; sub != nil {
			delete(p.subs, source)
			peers = s.dropTransportLocked(sub.transport, nil)
		}
	}
	s.mu.Unlock()
	closePeers(peers)
	return err
}

func (s *Server) requestKeyframe(p *session, pub *publication) {
	s.mu.Lock()
	if p.pub != pub || pub.videoSSRC == 0 || time.Since(pub.lastPLI) < 300*time.Millisecond {
		s.mu.Unlock()
		return
	}
	pub.lastPLI = time.Now()
	pc, ssrc := pub.pc, pub.videoSSRC
	s.mu.Unlock()
	_ = pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: ssrc}})
}

func (s *Server) forward(p *session, pub *publication, remote *webrtc.TrackRemote) {
	kind := remote.Kind()
	if !pub.wanted[kind] {
		return
	}
	capability := codecs[kind].RTPCodecCapability
	if !strings.EqualFold(remote.Codec().MimeType, capability.MimeType) {
		if kind != webrtc.RTPCodecTypeVideo || !strings.EqualFold(remote.Codec().MimeType, vp9Codec.MimeType) {
			return
		}
		capability = vp9Codec.RTPCodecCapability
	}
	local, err := webrtc.NewTrackLocalStaticRTP(capability, kind.String(), p.id)
	if err != nil {
		return
	}
	var base *webrtc.TrackLocalStaticRTP
	if kind == webrtc.RTPCodecTypeVideo && strings.EqualFold(capability.MimeType, webrtc.MimeTypeVP9) {
		base, _ = webrtc.NewTrackLocalStaticRTP(capability, kind.String(), p.id)
	}
	s.mu.Lock()
	if p.pub != pub || pub.active[kind] {
		s.mu.Unlock()
		return
	}
	pub.tracks[kind], pub.active[kind] = local, true
	if kind == webrtc.RTPCodecTypeVideo {
		pub.baseVideo = base
		pub.videoSSRC = uint32(remote.SSRC())
	}
	var peers []*webrtc.PeerConnection
	changed := false
	for _, other := range s.sessions {
		if slot := other.subs[p.id]; slot != nil {
			changed = true
			delete(other.subs, p.id)
			peers = s.dropTransportLocked(slot.transport, peers)
		}
	}
	if changed {
		pub.id = randomID(12)
	}
	s.notifyRosterLocked(p.room)
	s.mu.Unlock()
	closePeers(peers)

	bytesPerSecond := 350000 // 2.8 Mbps; the SDK targets less than this.
	if kind == webrtc.RTPCodecTypeAudio {
		bytesPerSecond = 24000
	}
	var filtered baseSequence
	var measuredLayer bool
	limiter := rate.NewLimiter(rate.Limit(bytesPerSecond), bytesPerSecond/2)
	for {
		packet, _, err := remote.ReadRTP()
		if err != nil {
			return
		}
		if kind == webrtc.RTPCodecTypeVideo && s.guard.audioOnly() {
			if base != nil {
				filtered.clearPending()
			}
			continue
		}
		if !limiter.AllowN(time.Now(), len(packet.Payload)+12) {
			continue
		}
		// Incoming IDs belong to the publisher SDP, not to each recipient's SDP.
		// The outgoing interceptors supply their own transport extensions.
		packet.Extension, packet.Extensions, packet.ExtensionProfile = false, nil, 0
		_ = local.WriteRTP(packet)
		if base != nil {
			if _, enhancement := temporalVideo(packet); enhancement {
				pub.enhancementPackets.Add(1)
				if !measuredLayer {
					measuredLayer = true
					s.mu.Lock()
					if p.pub == pub {
						s.notifyRosterLocked(p.room)
					}
					s.mu.Unlock()
				}
			}
			filtered.add(packet, time.Now(), func(r *rtp.Packet) { pub.basePackets.Add(1); _ = base.WriteRTP(r) })
		}
	}
}

func (s *Server) newPeer() (*webrtc.PeerConnection, error) {
	if !s.cfg.hasMediaRoute() || s.edge != nil && s.edge.check() != nil {
		return nil, ErrMediaUnavailable
	}
	return s.api.NewPeerConnection(webrtc.Configuration{BundlePolicy: webrtc.BundlePolicyMaxBundle, RTCPMuxPolicy: webrtc.RTCPMuxPolicyRequire})
}

func (s *Server) answerOffer(ctx context.Context, pc *webrtc.PeerConnection, offer string) (webrtc.SessionDescription, error) {
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); err != nil {
		return webrtc.SessionDescription{}, fmt.Errorf("%w: negotiate offer", ErrOffer)
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return webrtc.SessionDescription{}, fmt.Errorf("%w: create answer", ErrOffer)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		return webrtc.SessionDescription{}, fmt.Errorf("%w: set answer", ErrOffer)
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	select {
	case <-gathered:
		answer := pc.LocalDescription()
		if answer == nil {
			return webrtc.SessionDescription{}, ErrMediaUnavailable
		}
		return s.cleanAnswer(*answer)
	case <-ctx.Done():
		return webrtc.SessionDescription{}, ctx.Err()
	}
}

func (s *Server) cleanOffer(raw, direction, sessionID string) (string, []webrtc.RTPCodecType, error) {
	if len(raw) == 0 || len(raw) > maxOfferBytes {
		return "", nil, ErrOffer
	}
	var offer sdp.SessionDescription
	if err := offer.UnmarshalString(raw); err != nil || len(offer.MediaDescriptions) == 0 || len(offer.MediaDescriptions) > 2 {
		return "", nil, ErrOffer
	}
	kinds := make([]webrtc.RTPCodecType, 0, len(offer.MediaDescriptions))
	seen := make(map[webrtc.RTPCodecType]bool)
	for _, media := range offer.MediaDescriptions {
		kind := webrtc.NewRTPCodecType(media.MediaName.Media)
		if kind != webrtc.RTPCodecTypeAudio && kind != webrtc.RTPCodecTypeVideo || seen[kind] || media.MediaName.Port.Value == 0 ||
			strings.Join(media.MediaName.Protos, "/") != "UDP/TLS/RTP/SAVPF" || len(media.Attributes) > 180 {
			return "", nil, ErrOffer
		}
		seen[kind] = true
		kinds = append(kinds, kind)
		matchingDirection, rtcpMux := 0, false
		for _, a := range media.Attributes {
			switch a.Key {
			case "sendonly", "recvonly", "sendrecv", "inactive":
				if a.Key != direction {
					return "", nil, ErrOffer
				}
				matchingDirection++
			case "rtcp-mux":
				rtcpMux = true
			case "simulcast", "rid":
				return "", nil, ErrOffer
			}
		}
		if matchingDirection != 1 || !rtcpMux {
			return "", nil, ErrOffer
		}
		media.Attributes = s.filterCandidates(media.Attributes, sessionID)
	}
	if len(offer.Attributes) > 100 {
		return "", nil, ErrOffer
	}
	offer.Attributes = s.filterCandidates(offer.Attributes, sessionID)
	b, err := offer.Marshal()
	return string(b), kinds, err
}

// Only the configured host endpoint can be advertised. The allowlist is
// applied to the complete answer, independent of Pion interface discovery.
func (s *Server) cleanAnswer(answer webrtc.SessionDescription) (webrtc.SessionDescription, error) {
	if !s.cfg.hasMediaRoute() || s.edge != nil && s.edge.check() != nil {
		return webrtc.SessionDescription{}, ErrMediaUnavailable
	}
	var value sdp.SessionDescription
	if err := value.UnmarshalString(answer.SDP); err != nil {
		return webrtc.SessionDescription{}, err
	}
	expected := netip.MustParseAddr(s.cfg.AdvertiseIP)
	seen := false
	keep := func(attrs []sdp.Attribute) []sdp.Attribute {
		return selectCandidates(attrs, func(ip netip.Addr, port int, kind string, fields []string) bool {
			matches := ip == expected && port == s.mediaPort || s.ipv6 != nil && ip.String() == s.ipv6.advertised && port == s.ipv6.port
			if !matches || kind != "host" || !s.cfg.LocalDevelopment && !publicIP(ip) {
				return false
			}
			// A host candidate has no related address or port. Never emit a
			// candidate extension that can disclose the rewritten bind address.
			for i := 8; i < len(fields); i += 2 {
				if fields[i] == "raddr" || fields[i] == "rport" {
					return false
				}
			}
			seen = true
			return true
		})
	}
	value.Attributes = keep(value.Attributes)
	for _, media := range value.MediaDescriptions {
		media.Attributes = keep(media.Attributes)
	}
	if !seen {
		return webrtc.SessionDescription{}, ErrMediaUnavailable
	}
	encoded, err := value.Marshal()
	if err != nil {
		return webrtc.SessionDescription{}, err
	}
	answer.SDP = string(encoded)
	return answer, nil
}

func (s *Server) filterCandidates(attrs []sdp.Attribute, sessionID string) []sdp.Attribute {
	bind := netip.MustParseAddr(s.cfg.BindIP)
	advertised := netip.MustParseAddr(s.cfg.AdvertiseIP)
	return selectCandidates(attrs, func(ip netip.Addr, port int, kind string, _ []string) bool {
		if s.ipv6 == nil && ip.Is4() != bind.Is4() {
			return false
		}
		aliases := s.aliases
		if ip.Is6() && s.ipv6 != nil {
			advertised = netip.MustParseAddr(s.ipv6.advertised)
			aliases = s.ipv6.aliases
		} else {
			advertised = netip.MustParseAddr(s.cfg.AdvertiseIP)
		}
		if ip == advertised && kind == "relay" {
			if aliases == nil {
				return false
			}
			allocated := aliases.get(port)
			return allocated != nil && allocated.session == sessionID
		}
		if ip.IsLoopback() {
			return s.cfg.LocalDevelopment && advertised.IsLoopback() && kind != "relay"
		}
		return publicIP(ip) && ip != advertised
	})
}

func selectCandidates(attrs []sdp.Attribute, keep func(netip.Addr, int, string, []string) bool) []sdp.Attribute {
	out := attrs[:0]
	for _, a := range attrs {
		if a.Key != "candidate" {
			out = append(out, a)
			continue
		}
		fields := strings.Fields(a.Value)
		if len(fields) < 8 || len(fields)%2 != 0 || fields[1] != "1" || !strings.EqualFold(fields[2], "udp") || fields[6] != "typ" {
			continue
		}
		ip, ok := specificIP(fields[4])
		port, err := strconv.Atoi(fields[5])
		kind := fields[7]
		if !ok || err != nil || port < 1 || port > 65535 ||
			kind != "host" && kind != "srflx" && kind != "relay" && kind != "prflx" || !keep(ip, port, kind, fields) {
			continue
		}
		out = append(out, a)
	}
	return out
}
