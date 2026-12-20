package calls

import (
	"math"
	"time"

	"github.com/pion/webrtc/v4"
)

func (s *Server) RouteState() string {
	if s.edge != nil {
		if _, healthy := s.edge.status(); healthy {
			return "edge_ready"
		}
		return "edge_unavailable"
	}
	if s.cfg.LocalDevelopment {
		return "local_test"
	}
	if s.cfg.hasMediaRoute() {
		return "direct_configured"
	}
	return "unconfigured"
}

type RoomStats struct {
	VP9BasePackets           uint64         `json:"vp9BasePackets"`
	VP9EnhancementPackets    uint64         `json:"vp9EnhancementPackets"`
	Participants             int            `json:"participants"`
	PeerConnections          int            `json:"peerConnections"`
	ByState                  map[string]int `json:"byState"`
	RemoteCandidateTypes     map[string]int `json:"remoteCandidateTypes"`
	RTPPacketsReceived       uint64         `json:"rtpPacketsReceived"`
	RTPPacketsLost           uint64         `json:"rtpPacketsLost"`
	RTPBytesReceived         uint64         `json:"rtpBytesReceived"`
	WorstJitterMs            float64        `json:"worstJitterMs"`
	AvailableOutgoingBitrate uint64         `json:"availableOutgoingBitrate"`
}

// RoomStats collects snapshots only when an operator asks. No room or media
// settings are changed, and no candidate IP, user ID or payload is returned.
func (s *Server) RoomStats(room string) RoomStats {
	out := RoomStats{ByState: make(map[string]int), RemoteCandidateTypes: make(map[string]int)}
	var pcs []*webrtc.PeerConnection
	s.mu.Lock()
	for _, p := range s.sessions {
		if p.room != room || time.Now().After(p.expires) {
			continue
		}
		out.Participants++
		if p.pub != nil && p.pub.pc != nil {
			pcs = append(pcs, p.pub.pc)
			out.VP9BasePackets += p.pub.basePackets.Load()
			out.VP9EnhancementPackets += p.pub.enhancementPackets.Load()
		}
		for _, sub := range p.subs {
			if sub.pc != nil {
				pcs = append(pcs, sub.pc)
			}
		}
	}
	s.mu.Unlock()
	out.PeerConnections = len(pcs)
	for _, pc := range pcs {
		out.ByState[pc.ConnectionState().String()]++
		stats := pc.GetStats()
		for _, raw := range stats {
			switch stat := raw.(type) {
			case webrtc.InboundRTPStreamStats:
				out.RTPPacketsReceived += uint64(stat.PacketsReceived)
				out.RTPPacketsLost += uint64(max(0, stat.PacketsLost))
				out.RTPBytesReceived += stat.BytesReceived
				if stat.Jitter >= 0 && !math.IsInf(stat.Jitter, 0) {
					out.WorstJitterMs = max(out.WorstJitterMs, stat.Jitter*1000)
				}
			case webrtc.TransportStats:
				if pair, ok := stats[stat.SelectedCandidatePairID].(webrtc.ICECandidatePairStats); ok {
					if peer, ok := stats[pair.RemoteCandidateID].(webrtc.ICECandidateStats); ok {
						out.RemoteCandidateTypes[peer.CandidateType.String()]++
					}
					if pair.AvailableOutgoingBitrate > 0 && pair.AvailableOutgoingBitrate < 1e10 {
						out.AvailableOutgoingBitrate += uint64(pair.AvailableOutgoingBitrate)
					}
				}
			}
		}
	}
	return out
}
