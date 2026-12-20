package calls

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

// Only restart ICE on an existing authorized connection. Track topology,
// codecs, fingerprints, media directions and DTLS roles cannot be changed by
// this endpoint; create a new publication or subscription for those changes.
func restartShape(text string) (string, []string, []string, [][]string, error) {
	var offer sdp.SessionDescription
	if err := offer.UnmarshalString(text); err != nil {
		return "", nil, nil, nil, err
	}
	offer.Origin.SessionVersion = 0
	offer.ConnectionInformation = nil
	var ufrag, pwd []string
	var extensions [][]string
	clean := func(attrs []sdp.Attribute) []sdp.Attribute {
		out := attrs[:0]
		var ext []string
		for _, a := range attrs {
			switch a.Key {
			case "ice-ufrag":
				ufrag = append(ufrag, a.Value)
			case "ice-pwd":
				pwd = append(pwd, a.Value)
			case "extmap":
				ext = append(ext, a.Value)
			case "candidate", "end-of-candidates":
			default:
				out = append(out, a)
			}
		}
		extensions = append(extensions, ext)
		slices.SortFunc(out, func(a, b sdp.Attribute) int {
			if v := cmp.Compare(a.Key, b.Key); v != 0 {
				return v
			}
			return cmp.Compare(a.Value, b.Value)
		})
		return out
	}
	offer.Attributes = clean(offer.Attributes)
	for _, m := range offer.MediaDescriptions {
		m.MediaName.Port.Value = 9
		m.ConnectionInformation = nil
		m.Attributes = clean(m.Attributes)
	}
	encoded, err := offer.Marshal()
	return string(encoded), ufrag, pwd, extensions, err
}

func freshRestart(previous, next string) bool {
	a, au, ap, ae, err := restartShape(previous)
	if err != nil {
		return false
	}
	b, bu, bp, be, err := restartShape(next)
	if err != nil || a != b || len(au) == 0 || len(ap) == 0 || len(au) != len(bu) || len(ap) != len(bp) || len(ae) != len(be) {
		return false
	}
	// Browsers remove unnegotiated RTP extensions on their first restart.
	// Keeping or dropping an offered extension is safe here; new IDs or
	// remapped URIs require normal renegotiation, not this narrow endpoint.
	for i, ext := range be {
		for _, x := range ext {
			if !slices.Contains(ae[i], x) {
				return false
			}
		}
	}
	for _, v := range bu {
		if v == "" || slices.Contains(au, v) {
			return false
		}
	}
	for _, v := range bp {
		if v == "" || slices.Contains(ap, v) {
			return false
		}
	}
	return true
}

func (s *Server) Restart(ctx context.Context, room, owner, id, source, publicationID, offer string) (webrtc.SessionDescription, error) {
	var empty webrtc.SessionDescription
	if !s.cfg.hasMediaRoute() || s.edge != nil && s.edge.check() != nil {
		return empty, ErrMediaUnavailable
	}
	direction := "sendonly"
	if source != "" {
		direction = "recvonly"
	}
	clean, _, err := s.cleanOffer(offer, direction, id)
	if err != nil {
		return empty, err
	}
	s.mu.Lock()
	p, err := s.authLocked(room, owner, id)
	if err != nil {
		s.mu.Unlock()
		return empty, err
	}
	var tr *transport
	var pub *publication
	var sub *subscription
	var origin *session
	if source == "" {
		pub = p.pub
		if pub != nil {
			tr = &pub.transport
		}
	} else {
		sub = p.subs[source]
		origin = s.sessions[source]
		if sub != nil && origin != nil && origin.room == room && origin.pub != nil && origin.pub.id == publicationID {
			pub = origin.pub
			tr = &sub.transport
		}
	}
	if tr == nil || tr.pc == nil || !tr.ready {
		s.mu.Unlock()
		return empty, ErrMissing
	}
	if tr.restarting || time.Since(tr.restartAt) < time.Second {
		s.mu.Unlock()
		return empty, ErrBusy
	}
	tr.restarting = true
	tr.restartAt = time.Now()
	pc := tr.pc
	s.mu.Unlock()
	defer func() { s.mu.Lock(); tr.restarting = false; s.mu.Unlock() }()
	old := pc.CurrentRemoteDescription()
	if old == nil || pc.SignalingState() != webrtc.SignalingStateStable || !freshRestart(old.SDP, clean) {
		return empty, ErrOffer
	}
	answer, err := s.answerOffer(ctx, pc, clean)
	if err != nil {
		// A failed native ICE restart may leave a partially applied offer. A
		// new peer is the only safe fallback, rather than reusing that state.
		if sub == nil {
			s.endPublication(p, pub)
		} else {
			s.endSubscription(p, source, sub)
		}
		return empty, err
	}
	s.mu.Lock()
	valid := s.sessions[id] == p
	if sub == nil {
		valid = valid && p.pub == pub
	} else {
		valid = valid && p.subs[source] == sub && s.sessions[source] == origin && origin.pub == pub
	}
	s.mu.Unlock()
	if !valid {
		return empty, ErrMissing
	}
	return answer, nil
}
