package calls

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/turn/v5"
	"github.com/pion/webrtc/v4"
	"golang.org/x/time/rate"
)

const leaseTimeout = 90 * time.Second

var (
	ErrCapacity = errors.New("call service is at capacity")
	ErrMissing  = errors.New("call participant or publication not found")
	ErrBusy     = errors.New("a negotiation is in progress or was just attempted")
	ErrOffer    = errors.New("invalid call offer")
)

// Server owns the media sockets and all ephemeral participants. No media is
// written to disk. All media legs are DTLS-SRTP, and fan-out happens on-box.
type Server struct {
	cfg       Config
	api       *webrtc.API
	mux       ice.UDPMux
	mediaPort int
	turn      *turn.Server
	turnURLs  []string
	ctx       context.Context
	cancel    context.CancelFunc
	close     sync.Once

	mu         sync.Mutex
	sessions   map[string]*session
	transports int
}

type session struct {
	id, room, owner, name, turnPassword string
	expires                             time.Time
	pub                                 *publication
	allocationLimiter                   *rate.Limiter
	allocations                         int
	pubAttempt                          time.Time
	subs                                map[string]*subscription
}

type publication struct {
	id string
	transport
	tracks    map[webrtc.RTPCodecType]*webrtc.TrackLocalStaticRTP
	active    map[webrtc.RTPCodecType]bool
	videoSSRC uint32
	lastPLI   time.Time
}

type subscription struct {
	transport
	attempt time.Time
}

type transport struct {
	pc    *webrtc.PeerConnection
	ready bool
}

// Ticket contains the per-participant session and its private relay credentials.
type Ticket struct {
	ID         string             `json:"id"`
	ICEServers []webrtc.ICEServer `json:"iceServers"`
}

type Participant struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Publication string `json:"publication,omitempty"`
	Audio       bool   `json:"audio"`
	Video       bool   `json:"video"`
}

var codecs = map[webrtc.RTPCodecType]webrtc.RTPCodecParameters{
	webrtc.RTPCodecTypeAudio: {
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus,
			ClockRate: 48000, Channels: 2, SDPFmtpLine: "minptime=10;useinbandfec=1"}, PayloadType: 111,
	},
	webrtc.RTPCodecTypeVideo: {
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000,
			RTCPFeedback: []webrtc.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}}}, PayloadType: 96,
	},
}

func New(cfg Config) (*Server, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	m := &webrtc.MediaEngine{}
	for kind, codec := range codecs {
		if err := m.RegisterCodec(codec, kind); err != nil {
			return nil, err
		}
	}
	registry := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, registry); err != nil {
		return nil, err
	}
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(cfg.BindIP).To4(), Port: cfg.MediaPort})
	if err != nil {
		return nil, fmt.Errorf("listen for call media: %w", err)
	}
	port := udp.LocalAddr().(*net.UDPAddr).Port
	if port >= cfg.RelayMin && port <= cfg.RelayMax {
		_ = udp.Close()
		return nil, fmt.Errorf("calls media port overlaps relay range")
	}
	primary := &net.UDPAddr{IP: net.ParseIP(cfg.BindIP).To4(), Port: port}
	mux := webrtc.NewICEUDPMux(nil, udp)
	var settings webrtc.SettingEngine
	settings.SetLite(true)
	settings.SetNet(newMediaNetwork(primary.IP))
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	settings.SetICEUDPMux(mux)
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetICETimeouts(20*time.Second, 20*time.Second, 5*time.Second)
	settings.SetDTLSConnectContextMaker(func() (context.Context, func()) {
		return context.WithTimeout(context.Background(), 15*time.Second)
	})
	if primary.IP.String() != cfg.AdvertiseIP {
		if err := settings.SetICEAddressRewriteRules(webrtc.ICEAddressRewriteRule{
			External: []string{cfg.AdvertiseIP}, Local: primary.IP.String(), AsCandidateType: webrtc.ICECandidateTypeHost,
			Mode: webrtc.ICEAddressRewriteReplace,
		}); err != nil {
			_ = mux.Close()
			return nil, fmt.Errorf("configure calls media address: %w", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{cfg: cfg, mux: mux, mediaPort: port,
		ctx: ctx, cancel: cancel, sessions: make(map[string]*session),
		api: webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(registry), webrtc.WithSettingEngine(settings)),
	}
	if err := s.startRelay(); err != nil {
		s.Close()
		return nil, err
	}
	go s.reap()
	return s, nil
}

func (s *Server) Close() {
	s.close.Do(func() {
		s.cancel()
		if s.turn != nil {
			_ = s.turn.Close()
		}
		var peers []*webrtc.PeerConnection
		s.mu.Lock()
		for _, p := range s.sessions {
			peers = s.removeLocked(p, peers)
		}
		s.mu.Unlock()
		closePeers(peers)
		_ = s.mux.Close()
	})
}

func randomID(n int) string {
	b := make([]byte, n)
	rand.Read(b) // Modern Go's crypto/rand.Read is guaranteed to succeed.
	return hex.EncodeToString(b)
}

func (s *Server) Join(room, owner, name string) (Ticket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil || len(s.sessions) >= maxSessions {
		return Ticket{}, ErrCapacity
	}
	roomSize, accountSessions := 0, 0
	for _, other := range s.sessions {
		if other.room == room {
			roomSize++
		}
		if other.owner == owner {
			accountSessions++
		}
	}
	if roomSize >= MaxRoomParticipants || accountSessions >= 3 {
		return Ticket{}, ErrCapacity
	}
	p := &session{id: randomID(16), room: room, owner: owner, name: name,
		expires: time.Now().Add(leaseTimeout), subs: make(map[string]*subscription)}
	s.sessions[p.id] = p
	t := Ticket{ID: p.id, ICEServers: []webrtc.ICEServer{}}
	if len(s.turnURLs) != 0 {
		p.turnPassword = randomID(32)
		p.allocationLimiter = rate.NewLimiter(2, 40)
		t.ICEServers = append(t.ICEServers, webrtc.ICEServer{
			URLs: append([]string(nil), s.turnURLs...), Username: p.id, Credential: p.turnPassword,
			CredentialType: webrtc.ICECredentialTypePassword,
		})
	}
	return t, nil
}

func (s *Server) authLocked(room, owner, id string) (*session, error) {
	p := s.sessions[id]
	if p == nil || p.owner != owner || p.room != room || time.Now().After(p.expires) {
		return nil, ErrMissing
	}
	p.expires = time.Now().Add(leaseTimeout)
	return p, nil
}

func (s *Server) Roster(room, owner, id string) ([]Participant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.authLocked(room, owner, id); err != nil {
		return nil, err
	}
	result := make([]Participant, 0, MaxRoomParticipants)
	for _, p := range s.sessions {
		if p.room != room || time.Now().After(p.expires) {
			continue
		}
		row := Participant{ID: p.id, Name: p.name}
		if p.pub != nil && p.pub.ready {
			row.Audio, row.Video = p.pub.active[webrtc.RTPCodecTypeAudio], p.pub.active[webrtc.RTPCodecTypeVideo]
			if row.Audio || row.Video {
				row.Publication = p.pub.id
			}
		}
		result = append(result, row)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

func (s *Server) Leave(room, owner, id string) error {
	s.mu.Lock()
	p, err := s.authLocked(room, owner, id)
	var peers []*webrtc.PeerConnection
	if err == nil {
		peers = s.removeLocked(p, peers)
	}
	s.mu.Unlock()
	closePeers(peers)
	return err
}

// Evict closes active sessions of users no longer allowed in a room.
// Passing nil removes all its participants.
func (s *Server) Evict(room string, keep map[string]bool) {
	s.mu.Lock()
	var peers []*webrtc.PeerConnection
	for _, p := range s.sessions {
		if p.room == room && !keep[p.owner] {
			peers = s.removeLocked(p, peers)
		}
	}
	s.mu.Unlock()
	closePeers(peers)
}

// EvictIdentity drops sessions owned by a deleted auth record or auth collection.
func (s *Server) EvictIdentity(collection, owner string) {
	s.mu.Lock()
	var peers []*webrtc.PeerConnection
	for _, p := range s.sessions {
		if owner != "" && p.owner == owner || owner == "" && strings.HasPrefix(p.owner, collection+":") {
			peers = s.removeLocked(p, peers)
		}
	}
	s.mu.Unlock()
	closePeers(peers)
}

func (s *Server) dropTransportLocked(t transport, peers []*webrtc.PeerConnection) []*webrtc.PeerConnection {
	s.transports--
	if t.pc != nil {
		peers = append(peers, t.pc)
	}
	return peers
}

func (s *Server) dropPublicationLocked(p *session, peers []*webrtc.PeerConnection) []*webrtc.PeerConnection {
	if p.pub != nil {
		peers = s.dropTransportLocked(p.pub.transport, peers)
		p.pub = nil
	}
	for _, other := range s.sessions {
		if slot := other.subs[p.id]; slot != nil {
			delete(other.subs, p.id)
			peers = s.dropTransportLocked(slot.transport, peers)
		}
	}
	return peers
}

func (s *Server) removeLocked(p *session, peers []*webrtc.PeerConnection) []*webrtc.PeerConnection {
	delete(s.sessions, p.id)
	peers = s.dropPublicationLocked(p, peers)
	for source, sub := range p.subs {
		delete(p.subs, source)
		peers = s.dropTransportLocked(sub.transport, peers)
	}
	return peers
}

func closePeers(peers []*webrtc.PeerConnection) {
	for _, pc := range peers {
		_ = pc.Close()
	}
}

func (s *Server) reap() {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-t.C:
			s.mu.Lock()
			var peers []*webrtc.PeerConnection
			for _, p := range s.sessions {
				if now.After(p.expires) {
					peers = s.removeLocked(p, peers)
				}
			}
			s.mu.Unlock()
			closePeers(peers)
		}
	}
}

func (s *Server) MediaAddress() string {
	return net.JoinHostPort(s.cfg.AdvertiseIP, strconv.Itoa(s.mediaPort))
}

// Stats returns point-in-time counts without exposing room or account data.
type Stats struct {
	ActiveRooms      int `json:"activeRooms"`
	Sessions         int `json:"sessions"`
	MediaTransports  int `json:"mediaTransports"`
	RelayAllocations int `json:"relayAllocations"`
}

func (s *Server) Stats() Stats {
	s.mu.Lock()
	rooms := make(map[string]bool)
	for _, p := range s.sessions {
		rooms[p.room] = true
	}
	out := Stats{ActiveRooms: len(rooms), Sessions: len(s.sessions), MediaTransports: s.transports}
	s.mu.Unlock()
	if s.turn != nil {
		out.RelayAllocations = s.turn.AllocationCount()
	}
	return out
}
