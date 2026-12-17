package calls

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
	"golang.org/x/time/rate"
)

const maxOfferBytes = 48 << 10

func (s *Server) Publish(ctx context.Context, room, owner, id, offer string) (webrtc.SessionDescription, error) {
	clean, kinds, err := s.cleanOffer(offer, "sendonly")
	if err != nil {
		return webrtc.SessionDescription{}, err
	}
	pub := &publication{id: randomID(12), tracks: make(map[webrtc.RTPCodecType]*webrtc.TrackLocalStaticRTP), active: make(map[webrtc.RTPCodecType]bool)}
	for _, kind := range kinds {
		t, err := webrtc.NewTrackLocalStaticRTP(codecs[kind].RTPCodecCapability, kind.String(), id)
		if err != nil {
			return webrtc.SessionDescription{}, err
		}
		pub.tracks[kind] = t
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
	if p.pub == nil && s.transports >= maxTransports {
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
	answer, err := answerOffer(ctx, pc, clean)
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

func (s *Server) Subscribe(ctx context.Context, room, owner, id, source, publicationID, offer string) (webrtc.SessionDescription, error) {
	clean, kinds, err := s.cleanOffer(offer, "recvonly")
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
	var peers []*webrtc.PeerConnection
	if prev := p.subs[source]; prev != nil {
		if !prev.ready || time.Since(prev.attempt) < time.Second {
			s.mu.Unlock()
			return webrtc.SessionDescription{}, ErrBusy
		}
		peers = s.dropTransportLocked(prev.transport, nil)
	}
	if s.transports >= maxTransports {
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
		track := pub.tracks[kind]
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
	answer, err := answerOffer(ctx, pc, clean)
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
	local := pub.tracks[kind]
	if local == nil || !strings.EqualFold(remote.Codec().MimeType, codecs[kind].MimeType) {
		return
	}
	s.mu.Lock()
	if p.pub != pub || pub.active[kind] {
		s.mu.Unlock()
		return
	}
	pub.active[kind] = true
	if kind == webrtc.RTPCodecTypeVideo {
		pub.videoSSRC = uint32(remote.SSRC())
	}
	s.mu.Unlock()

	bytesPerSecond := 350000 // 2.8 Mbps; the SDK targets less than this.
	if kind == webrtc.RTPCodecTypeAudio {
		bytesPerSecond = 24000
	}
	limiter := rate.NewLimiter(rate.Limit(bytesPerSecond), bytesPerSecond/2)
	for {
		packet, _, err := remote.ReadRTP()
		if err != nil {
			return
		}
		if !limiter.AllowN(time.Now(), len(packet.Payload)+12) {
			continue
		}
		// Incoming IDs belong to the publisher SDP, not to each recipient's SDP.
		// The outgoing interceptors supply their own transport extensions.
		packet.Extension, packet.Extensions, packet.ExtensionProfile = false, nil, 0
		_ = local.WriteRTP(packet)
	}
}

func (s *Server) newPeer() (*webrtc.PeerConnection, error) {
	return s.api.NewPeerConnection(webrtc.Configuration{BundlePolicy: webrtc.BundlePolicyMaxBundle, RTCPMuxPolicy: webrtc.RTCPMuxPolicyRequire})
}

func answerOffer(ctx context.Context, pc *webrtc.PeerConnection, offer string) (webrtc.SessionDescription, error) {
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
		if answer == nil || !strings.Contains(answer.SDP, "a=candidate:") {
			return webrtc.SessionDescription{}, errors.New("calls media ICE listener did not produce a candidate")
		}
		return *answer, nil
	case <-ctx.Done():
		return webrtc.SessionDescription{}, ctx.Err()
	}
}

func (s *Server) cleanOffer(raw, direction string) (string, []webrtc.RTPCodecType, error) {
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
		media.Attributes = s.filterCandidates(media.Attributes)
	}
	if len(offer.Attributes) > 100 {
		return "", nil, ErrOffer
	}
	offer.Attributes = s.filterCandidates(offer.Attributes)
	b, err := offer.Marshal()
	return string(b), kinds, err
}

func (s *Server) filterCandidates(attrs []sdp.Attribute) []sdp.Attribute {
	out := attrs[:0]
	for _, a := range attrs {
		if a.Key != "candidate" {
			out = append(out, a)
			continue
		}
		fields := strings.Fields(a.Value)
		if len(fields) < 8 || fields[1] != "1" || !strings.EqualFold(fields[2], "udp") || fields[6] != "typ" {
			continue
		}
		ip, ipErr := netip.ParseAddr(fields[4])
		port, portErr := strconv.Atoi(fields[5])
		if ipErr != nil || !ip.Is4() || portErr != nil || port < 1 || port > 65535 {
			continue
		}
		if ip.IsLoopback() {
			dev := netip.MustParseAddr(s.cfg.AdvertiseIP).IsLoopback()
			if !dev && (ip.String() != "127.0.0.1" || fields[7] != "relay" || port < s.cfg.RelayMin || port > s.cfg.RelayMax) {
				continue
			}
		} else if !ip.IsGlobalUnicast() || ip.IsPrivate() || carrierNAT.Contains(ip) || ip.String() == s.cfg.AdvertiseIP && port != s.mediaPort {
			continue
		}
		out = append(out, a)
	}
	return out
}

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")
