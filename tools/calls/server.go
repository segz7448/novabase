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
	"sync/atomic"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/turn/v5"
	"github.com/pion/webrtc/v4"
	"golang.org/x/time/rate"
)

const leaseTimeout = 90 * time.Second

var (
	ErrCapacity         = errors.New("call service is at capacity")
	ErrMissing          = errors.New("call participant or publication not found")
	ErrBusy             = errors.New("a negotiation is in progress or was just attempted")
	ErrOffer            = errors.New("invalid call offer")
	ErrMediaUnavailable = errors.New("no configured Calls media route")
)

// Server owns the media sockets and all ephemeral participants. No media is
// written to disk. All media legs are DTLS-SRTP, and fan-out happens on-box.
type Server struct {
	ipv6            *secondaryMedia
	guard           *nodeGuard
	aliases         *turnAliases
	turnStats       turnCounters
	cfg             Config
	api             *webrtc.API
	mux             ice.UDPMux
	mediaPort       int
	localMediaPort  int
	turn            *turn.Server
	turnURLs        []string
	turnTLSWarnings []string
	edge            *edgeConnector
	ctx             context.Context
	cancel          context.CancelFunc
	close           sync.Once

	mu         sync.Mutex
	sessions   map[string]*session
	turnKeys   map[string]*session
	transports int
}

type secondaryMedia struct {
	aliases          *turnAliases
	bind, advertised string
	port             int
}

type session struct {
	watchers                  map[chan struct{}]struct{}
	id, room, owner, name     string
	turnCurrent, turnPrevious turnCredential
	bandwidth                 *rate.Limiter
	expires                   time.Time
	pub                       *publication
	allocationLimiter         *rate.Limiter
	allocations               int
	pubAttempt                time.Time
	subs                      map[string]*subscription
}

type turnCredential struct {
	username, password string
	until              time.Time
}

const turnCredentialTTL = 10 * time.Minute
const turnRefreshBefore = 3 * time.Minute

type publication struct {
	baseVideo                       *webrtc.TrackLocalStaticRTP
	basePackets, enhancementPackets atomic.Uint64
	wanted                          map[webrtc.RTPCodecType]bool
	id                              string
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
	restarting bool
	restartAt  time.Time
	pc         *webrtc.PeerConnection
	ready      bool
}

// Ticket contains the per-participant session and its private relay credentials.
type Ticket struct {
	AudioOnly     bool               `json:"audioOnly,omitempty"`
	ID            string             `json:"id"`
	ICEServers    []webrtc.ICEServer `json:"iceServers"`
	TURNExpiresAt time.Time          `json:"turnExpiresAt,omitzero"`
}

type Participant struct {
	VideoLayered bool   `json:"videoLayered,omitempty"`
	AudioOnly    bool   `json:"audioOnly,omitempty"`
	ID           string `json:"id"`
	Name         string `json:"name"`
	Publication  string `json:"publication,omitempty"`
	Audio        bool   `json:"audio"`
	Video        bool   `json:"video"`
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

var vp9Codec = webrtc.RTPCodecParameters{
	RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP9, ClockRate: 90000, SDPFmtpLine: "profile-id=0", RTCPFeedback: codecs[webrtc.RTPCodecTypeVideo].RTCPFeedback}, PayloadType: 98,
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
	if err := m.RegisterCodec(vp9Codec, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	registry := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, registry); err != nil {
		return nil, err
	}
	udpNetwork, _ := cfg.bindFamily()
	bindPort := cfg.MediaPort
	if cfg.Edge != nil {
		bindPort = 0
	}
	var udp *net.UDPConn
	var port int
	for attempt := 0; attempt < 8; attempt++ {
		var err error
		udp, err = net.ListenUDP(udpNetwork, &net.UDPAddr{IP: net.ParseIP(cfg.BindIP), Port: bindPort})
		if err != nil {
			return nil, fmt.Errorf("listen for call media: %w", err)
		}
		port = udp.LocalAddr().(*net.UDPAddr).Port
		if port < cfg.RelayMin || port > cfg.RelayMax {
			break
		}
		_ = udp.Close()
		udp = nil
	}
	if udp == nil {
		return nil, fmt.Errorf("calls media port overlaps relay range")
	}
	publicPort := port
	if cfg.Edge != nil {
		publicPort = cfg.MediaPort
	}
	primary := udp.LocalAddr().(*net.UDPAddr)
	var edge *edgeConnector
	var err error
	var media net.PacketConn = udp
	if cfg.Edge != nil {
		edge, err = newEdgeConnector(cfg)
		if err != nil {
			_ = udp.Close()
			return nil, err
		}
		edge.media = newEdgePacketConn(edgeMedia, udp, edge.send)
		edge.media.localPeer = func(a *net.UDPAddr) bool {
			return a.IP.IsLoopback() && a.Port >= cfg.RelayMin && a.Port <= cfg.RelayMax
		}
		media = edge.media
	}
	loopback := net.IPv4(127, 0, 0, 1)
	if udpNetwork == "udp6" {
		loopback = net.IPv6loopback
	}
	aliases := &turnAliases{active: make(map[int]*turnAlias), advertised: net.ParseIP(cfg.AdvertiseIP), loopback: loopback}
	iceConn := &mediaAliasConn{PacketConn: media, aliases: aliases, publicPort: publicPort}
	var mux ice.UDPMux = webrtc.NewICEUDPMux(nil, iceConn)
	var v6 *secondaryMedia
	networkType := webrtc.NetworkTypeUDP4
	if udpNetwork == "udp6" {
		networkType = webrtc.NetworkTypeUDP6
	}
	networks := []webrtc.NetworkType{networkType}
	ips := []net.IP{primary.IP}
	var rules []webrtc.ICEAddressRewriteRule
	rewrite := func(bind, advertised string) {
		if bind != advertised {
			rules = append(rules, webrtc.ICEAddressRewriteRule{External: []string{advertised}, Local: bind, AsCandidateType: webrtc.ICECandidateTypeHost, Mode: webrtc.ICEAddressRewriteReplace})
		}
	}
	rewrite(primary.IP.String(), cfg.AdvertiseIP)
	if cfg.BindIPv6 != "" {
		second, e := net.ListenUDP("udp6", &net.UDPAddr{IP: net.ParseIP(cfg.BindIPv6), Port: publicPort})
		if e != nil {
			_ = mux.Close()
			return nil, fmt.Errorf("listen for IPv6 Calls media: %w", e)
		}
		secondaryAlias := &turnAliases{active: make(map[int]*turnAlias), advertised: net.ParseIP(cfg.AdvertiseIPv6), loopback: net.IPv6loopback}
		mux = ice.NewMultiUDPMuxDefault(mux, webrtc.NewICEUDPMux(nil, &mediaAliasConn{PacketConn: second, aliases: secondaryAlias, publicPort: publicPort}))
		v6 = &secondaryMedia{aliases: secondaryAlias, bind: cfg.BindIPv6, advertised: cfg.AdvertiseIPv6, port: publicPort}
		ips = append(ips, net.ParseIP(cfg.BindIPv6))
		networks = append(networks, webrtc.NetworkTypeUDP6)
		rewrite(cfg.BindIPv6, cfg.AdvertiseIPv6)
	}
	var settings webrtc.SettingEngine
	settings.SetLite(true)
	settings.SetNet(newMediaNetwork(ips...))
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	settings.SetICEUDPMux(mux)
	settings.SetNetworkTypes(networks)
	for _, ip := range ips {
		if ip.IsLoopback() {
			settings.SetIncludeLoopbackCandidate(true)
			break
		}
	}

	settings.SetICETimeouts(20*time.Second, 20*time.Second, 5*time.Second)
	settings.SetDTLSConnectContextMaker(func() (context.Context, func()) {
		return context.WithTimeout(context.Background(), 15*time.Second)
	})
	if len(rules) > 0 {
		if err := settings.SetICEAddressRewriteRules(rules...); err != nil {
			_ = mux.Close()
			return nil, fmt.Errorf("configure Calls media addresses: %w", err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{ipv6: v6, guard: cfg.nodeGuard, cfg: cfg, mux: mux, mediaPort: publicPort, localMediaPort: port, edge: edge, aliases: aliases,
		ctx: ctx, cancel: cancel, sessions: make(map[string]*session), turnKeys: make(map[string]*session),
		api: webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(registry), webrtc.WithSettingEngine(settings)),
	}
	if cfg.hasMediaRoute() {
		if err := s.startRelay(); err != nil {
			s.Close()
			return nil, err
		}
	}
	if edge != nil {
		go edge.run(s.ctx)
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

// ResetSessions retires a relay generation without destroying its health link
// or listeners. SQLite membership and Personal Calls live outside this server.
func (s *Server) ResetSessions() {
	s.mu.Lock()
	var peers []*webrtc.PeerConnection
	for _, p := range s.sessions {
		peers = s.removeLocked(p, peers)
	}
	s.mu.Unlock()
	closePeers(peers)
}

func randomID(n int) string {
	b := make([]byte, n)
	rand.Read(b) // Modern Go's crypto/rand.Read is guaranteed to succeed.
	return hex.EncodeToString(b)
}

func (s *Server) Join(room, owner, name string) (Ticket, error) {
	return s.join(room, owner, name, false)
}
func (s *Server) JoinSingle(room, owner, name string) (Ticket, error) {
	return s.join(room, owner, name, true)
}
func (s *Server) join(room, owner, name string, single bool) (Ticket, error) {
	var old []*webrtc.PeerConnection
	s.mu.Lock()
	defer func() { s.mu.Unlock(); closePeers(old) }()
	if s.guard.protected() {
		return Ticket{}, ErrDeviceGuard
	}
	if single {
		for _, p := range s.sessions {
			if p.room == room && p.owner == owner {
				old = s.removeLocked(p, old)
			}
		}
	}

	if s.ctx.Err() != nil || len(s.sessions) >= maxSessions {
		return Ticket{}, ErrCapacity
	}
	roomSize, accountSessions, collectionSessions := 0, 0, 0
	collection, _, _ := strings.Cut(owner, ":")
	for _, other := range s.sessions {
		if other.room == room {
			roomSize++
		}
		if collection == ownerCollection(other.owner) {
			collectionSessions++
		}
		if other.owner == owner {
			accountSessions++
		}
	}
	if roomSize >= MaxRoomParticipants || accountSessions >= 3 || collectionSessions >= s.cfg.CollectionSessions {
		return Ticket{}, ErrCapacity
	}
	p := &session{id: randomID(16), room: room, owner: owner, name: name,
		expires: time.Now().Add(leaseTimeout), subs: make(map[string]*subscription)}
	s.sessions[p.id] = p
	s.notifyRosterLocked(room)
	p.allocationLimiter = rate.NewLimiter(2, 40)
	p.bandwidth = rate.NewLimiter(1_250_000, 250_000) // 10 Mbit/s per session, both directions combined.
	return s.ticketLocked(p), nil
}

func ownerCollection(owner string) string { c, _, _ := strings.Cut(owner, ":"); return c }
func (s *Server) collectionTransportCountLocked(owner string) int {
	collection := ownerCollection(owner)
	count := 0
	for _, p := range s.sessions {
		if ownerCollection(p.owner) == collection {
			count += len(p.subs)
			if p.pub != nil {
				count++
			}
		}
	}
	return count
}

func (s *Server) ticketLocked(p *session) Ticket {
	t := Ticket{AudioOnly: s.guard.audioOnly(), ID: p.id, ICEServers: []webrtc.ICEServer{}}
	if len(s.turnURLs) == 0 || s.edge != nil && s.edge.check() != nil {
		return t
	}
	now := time.Now()
	if p.turnCurrent.until.Sub(now) <= turnRefreshBefore {
		delete(s.turnKeys, p.turnPrevious.username)
		p.turnPrevious = p.turnCurrent
		p.turnCurrent = turnCredential{randomID(16), randomID(32), now.Add(turnCredentialTTL)}
		s.turnKeys[p.turnCurrent.username] = p
	}
	cred := p.turnCurrent
	t.ICEServers = append(t.ICEServers, webrtc.ICEServer{
		URLs: append([]string(nil), s.turnURLs...), Username: cred.username, Credential: cred.password,
		CredentialType: webrtc.ICECredentialTypePassword,
	})
	t.TURNExpiresAt = cred.until
	return t
}

func (s *Server) RefreshTicket(room, owner, id string) (Ticket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.authLocked(room, owner, id)
	if err != nil {
		return Ticket{}, err
	}
	return s.ticketLocked(p), nil
}

func (s *Server) turnAuthLocked(username string, now time.Time) (*session, turnCredential) {
	p := s.turnKeys[username]
	if p == nil || !now.Before(p.expires) {
		return nil, turnCredential{}
	}
	cred := p.turnCurrent
	if cred.username != username {
		cred = p.turnPrevious
	}
	if cred.username != username || !now.Before(cred.until) {
		return nil, turnCredential{}
	}
	return p, cred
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
		row := Participant{ID: p.id, Name: p.name, AudioOnly: p.id == id && s.guard.audioOnly()}
		if p.pub != nil && p.pub.ready {
			row.VideoLayered = p.pub.enhancementPackets.Load() > 0
			row.Audio, row.Video = p.pub.active[webrtc.RTPCodecTypeAudio], p.pub.active[webrtc.RTPCodecTypeVideo]
			if s.guard.audioOnly() {
				row.Video = false
			}
			if row.Audio || row.Video {
				row.Publication = p.pub.id
			}
		}
		result = append(result, row)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

func (s *Server) publishGuardChange() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.sessions {
		wakeRoster(p)
	}
}

func (s *Server) WatchRoster(room, owner, id string) (<-chan struct{}, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.authLocked(room, owner, id)
	if err != nil {
		return nil, nil, err
	}
	if len(p.watchers) >= 2 {
		return nil, nil, ErrCapacity
	}
	if p.watchers == nil {
		p.watchers = make(map[chan struct{}]struct{})
	}
	ch := make(chan struct{}, 1)
	p.watchers[ch] = struct{}{}
	return ch, func() { s.mu.Lock(); defer s.mu.Unlock(); delete(p.watchers, ch) }, nil
}
func wakeRoster(p *session) {
	for c := range p.watchers {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}
func (s *Server) notifyRosterLocked(room string) {
	for _, p := range s.sessions {
		if p.room == room {
			wakeRoster(p)
		}
	}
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
		s.notifyRosterLocked(p.room)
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
	wakeRoster(p)
	s.notifyRosterLocked(p.room)
	delete(s.turnKeys, p.turnCurrent.username)
	delete(s.turnKeys, p.turnPrevious.username)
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
	if !s.cfg.hasMediaRoute() || s.edge != nil && s.edge.check() != nil {
		return ""
	}
	return net.JoinHostPort(s.cfg.AdvertiseIP, strconv.Itoa(s.mediaPort))
}

func (s *Server) MediaAddresses() []string {
	one := s.MediaAddress()
	if one == "" {
		return nil
	}
	if s.ipv6 == nil {
		return []string{one}
	}
	return []string{one, net.JoinHostPort(s.ipv6.advertised, strconv.Itoa(s.ipv6.port))}
}

// Stats returns point-in-time counts without exposing room or account data.
type Stats struct {
	TURNTLSWarnings  []string    `json:"turnTLSWarnings,omitempty"`
	TURNAuthAccepted uint64      `json:"turnAuthAccepted"`
	TURNAuthRejected uint64      `json:"turnAuthRejected"`
	TURNQuotaDenied  uint64      `json:"turnQuotaDenied"`
	TURNRelayedBytes uint64      `json:"turnRelayedBytes"`
	ActiveRooms      int         `json:"activeRooms"`
	Sessions         int         `json:"sessions"`
	MediaTransports  int         `json:"mediaTransports"`
	RelayAllocations int         `json:"relayAllocations"`
	Edge             *EdgeStatus `json:"edge,omitempty"`
}

type EdgeStatus struct {
	Healthy         bool   `json:"healthy"`
	Region          string `json:"region,omitempty"`
	ActiveEndpoints int    `json:"activeEndpoints"`
	Capacity        int    `json:"capacity"`
}

func (s *Server) Stats() Stats {
	s.mu.Lock()
	rooms := make(map[string]bool)
	for _, p := range s.sessions {
		rooms[p.room] = true
	}
	out := Stats{TURNTLSWarnings: append([]string(nil), s.turnTLSWarnings...), ActiveRooms: len(rooms), Sessions: len(s.sessions), MediaTransports: s.transports,
		TURNAuthAccepted: s.turnStats.accepted.Load(), TURNAuthRejected: s.turnStats.rejected.Load(), TURNQuotaDenied: s.turnStats.limited.Load(), TURNRelayedBytes: s.turnStats.bytes.Load()}
	s.mu.Unlock()
	if s.turn != nil {
		out.RelayAllocations = s.turn.AllocationCount()
	}
	if s.edge != nil {
		a, healthy := s.edge.status()
		out.Edge = &EdgeStatus{healthy, a.Region, a.Active, a.Capacity}
	}
	return out
}
