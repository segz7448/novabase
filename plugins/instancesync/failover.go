package instancesync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/instancesync/internal/elected"
	"github.com/segz7448/novabase/plugins/instancesync/internal/pair"
	"github.com/segz7448/novabase/plugins/instancesync/internal/wire"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

const (
	voterCount    = 3
	electedPath   = "/api/novabase/instance-sync/v3/"
	raftBodyLimit = 34 << 20
	// An election takes a second or two. A longer backoff would leave writers
	// idle well after a replacement hub is ready.
	retryCeiling = 3 * time.Second
)

var initialVoters = []uint64{1, 2, 3}

type failoverLink struct {
	origin   string
	in, out  string // environment variable names, not token values
	messages chan []byte
}

type failoverRuntime struct {
	p      *plugin
	links  map[uint8]failoverLink
	client *http.Client
	node   atomic.Pointer[elected.Node]
	acked  int64         // owned by the ack loop
	good   atomic.Uint32 // last voter that answered, for non-voters
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

func newFailoverRuntime(p *plugin, transport http.RoundTripper) (*failoverRuntime, error) {
	f := &failoverRuntime{p: p, links: make(map[uint8]failoverLink), client: &http.Client{Transport: transport, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	seen := map[string]bool{}
	for slot, l := range p.config.Links {
		in, out := os.Getenv(l.InboundTokenEnv), os.Getenv(l.OutboundTokenEnv)
		if err := wire.ValidateCredentials(in, out); err != nil {
			return nil, err
		}
		if seen[in] || seen[out] {
			return nil, errors.New("elected hub link credentials may not be reused")
		}
		seen[in], seen[out] = true, true
		// Reuse the fixed HTTPS origin validation for the existing transport.
		if _, err := wire.NewHubSender(l.Origin, p.config.Slot, func() string { return out }, transport); err != nil {
			return nil, err
		}
		f.links[slot] = failoverLink{origin: strings.TrimSuffix(l.Origin, "/"), in: l.InboundTokenEnv, out: l.OutboundTokenEnv, messages: make(chan []byte, 64)}
	}
	return f, nil
}

func (f *failoverRuntime) routes(e *core.ServeEvent) {
	if f.p.config.Slot < voterCount {
		e.Router.POST(electedPath+"{slot}/raft", f.raft)
		e.Router.POST(electedPath+"{slot}/submit", f.submit)
		e.Router.GET(electedPath+"{slot}/feed", f.feed)
		e.Router.GET(electedPath+"{slot}/snapshot", f.snapshot)
		e.Router.POST(electedPath+"{slot}/ack", f.ack)
	}
}

func (f *failoverRuntime) status(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var slot *uint8
	if n := f.node.Load(); n != nil {
		if s, ok := elected.VoterSlot(n.Leader()); ok {
			slot = &s
		}
	}
	out := map[string]any{"slot": f.p.config.Slot, "voter": f.p.config.Slot < voterCount, "observedLeaderSlot": slot}
	applied, err := pair.FeedCursor(f.p.app)
	if err != nil {
		return e.Error(http.StatusServiceUnavailable, "Replication state unavailable.", nil)
	}
	out["appliedPosition"] = applied
	// Only voters hold the shared feed. A copy whose confirmed position stops
	// moving is the reason retained frames grow.
	if n := f.node.Load(); n != nil {
		relay, err := n.Relay()
		if err != nil {
			return e.Error(http.StatusServiceUnavailable, "Replication state unavailable.", nil)
		}
		out["relay"] = relay
		out["voterID"] = n.ID()
		out["voting"] = n.Active()
		out["voters"] = n.VoterIDs()
	}
	return e.JSON(http.StatusOK, out)
}

// members adds or removes a writer. It must be sent to the elected hub, which
// the election status endpoint names.
func (f *failoverRuntime) members(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var in pair.MemberChange
	if err := decodeElected(e.Request.Body, &in); err != nil {
		return e.BadRequestError("Expected slot, node, epoch or slot, remove.", nil)
	}
	n := f.node.Load()
	if n == nil || n.Leader() != n.ID() {
		return e.Error(http.StatusConflict, "Send this to the elected hub.", nil)
	}
	if _, linked := f.links[in.Slot]; !in.Remove && !linked && in.Slot != f.p.config.Slot {
		return e.BadRequestError("Configure this voter's link for that slot first.", nil)
	}
	ctx, cancel := context.WithTimeout(e.Request.Context(), 5*time.Second)
	defer cancel()
	position, err := n.Change(ctx, in)
	if errors.Is(err, elected.ErrMembership) {
		return e.BadRequestError(strings.TrimPrefix(err.Error(), elected.ErrMembership.Error()+"\n"), nil)
	}
	if err != nil {
		return e.Error(http.StatusServiceUnavailable, "Change not confirmed; check the election status before retrying.", nil)
	}
	return e.JSON(http.StatusOK, map[string]any{"position": position})
}

func (f *failoverRuntime) auth(e *core.RequestEvent) (uint8, error) {
	e.Response.Header().Set("Cache-Control", "no-store")
	v, err := strconv.ParseUint(e.Request.PathValue("slot"), 10, 8)
	l, ok := f.links[uint8(v)]
	if err != nil || !ok || e.Request.TLS == nil {
		return 0, e.UnauthorizedError("Instance link is not authorized.", nil)
	}
	got, ok := strings.CutPrefix(e.Request.Header.Get("Authorization"), "Bearer ")
	want := os.Getenv(l.in)
	if !ok || len(want) < 43 || len(got) < 43 || len(got) > 128 {
		return 0, e.UnauthorizedError("Instance link is not authorized.", nil)
	}
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(want))
	if subtle.ConstantTimeCompare(a[:], b[:]) != 1 {
		return 0, e.UnauthorizedError("Instance link is not authorized.", nil)
	}
	// A removed member keeps its credential in our config; refuse it anyway.
	if n := f.node.Load(); n != nil && v >= voterCount {
		members, err := n.Members()
		if err != nil {
			return 0, e.Error(http.StatusServiceUnavailable, "Replication state unavailable.", nil)
		}
		if v >= uint64(len(members)) || members[v].Node == "" {
			return 0, e.ForbiddenError("That slot has no member.", nil)
		}
	}
	return uint8(v), nil
}

func (f *failoverRuntime) raft(e *core.RequestEvent) error {
	slot, err := f.auth(e)
	if err != nil {
		return err
	}
	if slot >= voterCount {
		return e.ForbiddenError("Only voters exchange election messages.", nil)
	}
	n := f.node.Load()
	if n == nil {
		return e.Error(http.StatusServiceUnavailable, "Voter not ready.", nil)
	}
	body, err := io.ReadAll(http.MaxBytesReader(e.Response, e.Request.Body, raftBodyLimit))
	if err != nil {
		return e.BadRequestError("Invalid election message size.", nil)
	}
	// Validate the whole batch before acting on any of it.
	var batch []*pb.Message
	for len(body) > 0 {
		if len(body) < 4 || uint64(binary.BigEndian.Uint32(body)) > uint64(len(body)-4) {
			return e.BadRequestError("Invalid election message.", nil)
		}
		size := int(binary.BigEndian.Uint32(body))
		m := &pb.Message{}
		if err := proto.Unmarshal(body[4:4+size], m); err != nil || !validRaftRoute(n, slot, m) {
			return e.BadRequestError("Invalid election message.", nil)
		}
		switch m.GetType() {
		case pb.MsgApp, pb.MsgAppResp, pb.MsgVote, pb.MsgVoteResp, pb.MsgHeartbeat, pb.MsgHeartbeatResp, pb.MsgPreVote, pb.MsgPreVoteResp, pb.MsgSnap:
		default:
			return e.BadRequestError("Unsupported election message.", nil)
		}
		batch = append(batch, m)
		body = body[4+size:]
	}
	for _, m := range batch {
		if err := n.Step(e.Request.Context(), m); err != nil {
			return e.Error(http.StatusServiceUnavailable, "Voter busy.", nil)
		}
	}
	return e.NoContent(http.StatusNoContent)
}

func validRaftRoute(n *elected.Node, slot uint8, m *pb.Message) bool {
	source, ok := elected.VoterSlot(m.GetFrom())
	return ok && source == slot && n.Knows(m.GetFrom()) && m.GetTo() == n.ID()
}

func decodeElected(r io.Reader, dst any) error {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("expected one replication message")
	}
	return nil
}

func (f *failoverRuntime) submit(e *core.RequestEvent) error {
	slot, err := f.auth(e)
	if err != nil {
		return err
	}
	n := f.node.Load()
	if n == nil || n.Leader() != n.ID() {
		return e.Error(http.StatusServiceUnavailable, "Elected hub not here.", nil)
	}
	if !activeVoterRequest(e, slot, n) {
		return e.ForbiddenError("That voter identity has been retired.", nil)
	}
	var w pair.Window
	if err := decodeElected(http.MaxBytesReader(e.Response, e.Request.Body, wire.Limit), &w); err != nil || slot != w.Slot {
		return e.BadRequestError("Invalid writer window.", nil)
	}
	if err := f.p.pair.ValidateIngress(f.p.app, w); err != nil {
		return e.BadRequestError("Writer window outside the agreed scope.", nil)
	}
	ctx, cancel := context.WithTimeout(e.Request.Context(), 3*time.Second)
	defer cancel()
	if err := n.Submit(ctx, w); err != nil {
		return e.Error(http.StatusServiceUnavailable, "Writer window not acknowledged.", nil)
	}
	return e.JSON(http.StatusOK, wire.Ack{Sender: w.Sender, Epoch: w.Epoch, Head: w.Head})
}

func activeVoterRequest(e *core.RequestEvent, slot uint8, n *elected.Node) bool {
	if slot >= voterCount {
		return true
	}
	id := uint64(slot) + 1
	if header := e.Request.Header.Get("NovaBase-Voter-ID"); header != "" {
		var err error
		id, err = strconv.ParseUint(header, 10, 64)
		if err != nil {
			return false
		}
	}
	s, ok := elected.VoterSlot(id)
	return ok && s == slot && n.HasVoter(id)
}

func (f *failoverRuntime) feed(e *core.RequestEvent) error {
	slot, err := f.auth(e)
	if err != nil {
		return err
	}
	n := f.node.Load()
	if n == nil {
		return e.Error(http.StatusServiceUnavailable, "Voter not ready.", nil)
	}
	if !activeVoterRequest(e, slot, n) {
		return e.ForbiddenError("That voter identity has been retired.", nil)
	}
	after, err := strconv.ParseInt(e.Request.URL.Query().Get("after"), 10, 64)
	if err != nil || after < 0 {
		return e.BadRequestError("Invalid relay position.", nil)
	}
	frames, err := n.Batch(after)
	if errors.Is(err, elected.ErrCompacted) {
		return e.Error(http.StatusGone, "This copy is older than the group; recover it and pair again.", nil)
	}
	if err != nil {
		return e.Error(http.StatusServiceUnavailable, "Relay feed unavailable.", nil)
	}
	if len(frames) == 0 {
		return e.NoContent(http.StatusNoContent)
	}
	return e.JSON(http.StatusOK, feedBatch{frames})
}

type feedAck struct {
	Position int64 `json:"position"`
}

func (f *failoverRuntime) ack(e *core.RequestEvent) error {
	slot, err := f.auth(e)
	if err != nil {
		return err
	}
	n := f.node.Load()
	if n == nil || n.Leader() != n.ID() {
		return e.Error(http.StatusServiceUnavailable, "Elected hub not here.", nil)
	}
	if !activeVoterRequest(e, slot, n) {
		return e.ForbiddenError("That voter identity has been retired.", nil)
	}
	var in feedAck
	if err := decodeElected(http.MaxBytesReader(e.Response, e.Request.Body, 1024), &in); err != nil || in.Position < 1 {
		return e.BadRequestError("Invalid acknowledgment.", nil)
	}
	ctx, cancel := context.WithTimeout(e.Request.Context(), 3*time.Second)
	defer cancel()
	if err := n.Ack(ctx, slot, in.Position); err != nil {
		return e.Error(http.StatusServiceUnavailable, "Acknowledgment not recorded.", nil)
	}
	return e.NoContent(http.StatusNoContent)
}

// report tells the elected hub how far this copy is durably applied. Resending
// after a restart is harmless because a receipt never moves backwards.
func (f *failoverRuntime) report(ctx context.Context) error {
	if n := f.node.Load(); n != nil && !n.Active() {
		return elected.ErrNotLeader
	}
	position, err := pair.MarkDurable(ctx, f.p.app)
	if err != nil || position <= f.acked {
		return err
	}
	data, err := json.Marshal(feedAck{position})
	if err != nil {
		return err
	}
	for _, slot := range f.orderedVoters() {
		if slot == f.p.config.Slot {
			if n := f.node.Load(); n != nil {
				c, cancel := context.WithTimeout(ctx, 3*time.Second)
				err := n.Ack(c, slot, position)
				cancel()
				if err == nil {
					f.acked = position
					return nil
				}
			}
			continue
		}
		res, err := f.request(ctx, slot, http.MethodPost, "ack", data, nil)
		if err != nil {
			continue
		}
		res.Body.Close()
		if res.StatusCode == http.StatusNoContent {
			f.good.Store(uint32(slot))
			f.acked = position
			return nil
		}
	}
	return elected.ErrNotLeader
}

func (f *failoverRuntime) request(ctx context.Context, slot uint8, method, path string, data []byte, query url.Values) (*http.Response, error) {
	link, ok := f.links[slot]
	if !ok {
		return nil, errors.New("instance link not configured")
	}
	target := link.origin + electedPath + strconv.Itoa(int(f.p.config.Slot)) + "/" + path
	if query != nil {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+os.Getenv(link.out))
	req.Header.Set("Content-Type", "application/json")
	if n := f.node.Load(); n != nil {
		req.Header.Set("NovaBase-Voter-ID", strconv.FormatUint(n.ID(), 10))
	}
	return f.client.Do(req)
}

func (f *failoverRuntime) send(to uint64, raw []byte) bool {
	slot, eligible := elected.VoterSlot(to)
	if !eligible || len(raw)+4 > raftBodyLimit {
		return false
	}
	l, ok := f.links[slot]
	if !ok {
		return false
	}
	select {
	case l.messages <- raw:
		return true
	default:
		return false
	}
}

func (f *failoverRuntime) sender(ctx context.Context, slot uint8, in <-chan []byte) {
	// Everything already queued travels in one request. Sending one message per
	// round trip cannot keep up with a distant voter, and the queue then delays
	// every commit.
	var held []byte
	for ctx.Err() == nil {
		first := held
		held = nil
		if first == nil {
			select {
			case <-ctx.Done():
				return
			case first = <-in:
			}
		}
		body := appendMessage(nil, first)
	drain:
		for {
			select {
			case next := <-in:
				if len(body)+len(next)+4 > raftBodyLimit {
					held = next
					break drain
				}
				body = appendMessage(body, next)
			default:
				break drain
			}
		}
		// Large appends over a long link need more than a heartbeat's time.
		c, cancel := context.WithTimeout(ctx, 1500*time.Millisecond+time.Duration(len(body)>>20)*500*time.Millisecond)
		r, err := f.request(c, slot, http.MethodPost, "raft", body, nil)
		if err == nil {
			r.Body.Close()
		}
		cancel()
	}
}

func appendMessage(body, message []byte) []byte {
	return append(binary.BigEndian.AppendUint32(body, uint32(len(message))), message...)
}

func (f *failoverRuntime) start() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cancel != nil {
		return nil
	}
	// No stale messages may survive a hook-driven local restart.
	for _, l := range f.links {
		select {
		case <-l.messages:
		default:
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var n *elected.Node
	if f.p.config.Slot < voterCount {
		var err error
		var id uint64
		id, err = bindVoter(f.p.app, f.p.config.Slot)
		if err != nil {
			cancel()
			return err
		}
		n, err = elected.Start(ctx, f.p.app, id, f.p.pair.ContractID(), initialVoters, f.p.config.Members, f.send, func() error {
			return recordVoterID(ctx, f.p.app, id)
		})
		if err != nil {
			cancel()
			return err
		}
		f.node.Store(n)
	}
	f.done = make(chan struct{})
	f.cancel = cancel
	go func() {
		defer close(f.done)
		var wg sync.WaitGroup
		run := func(fn func()) { wg.Add(1); go func() { defer wg.Done(); fn() }() }
		if n != nil {
			for slot, l := range f.links {
				if slot < voterCount {
					// Several in flight, so a distant voter is not limited to one
					// message per round trip and heartbeats are not queued behind
					// appends. The election library tolerates reordering.
					for range 4 {
						run(func() { f.sender(ctx, slot, l.messages) })
					}
				}
			}
		}
		run(func() { f.p.relieve(ctx) })
		run(func() { f.p.runCapped(ctx, retryCeiling, f.push) })
		run(func() { f.p.runCapped(ctx, retryCeiling, f.pull) })
		run(func() { f.p.runCapped(ctx, retryCeiling, f.report) })
		<-ctx.Done()
		wg.Wait()
		if n != nil {
			n.Stop()
			f.node.Store(nil)
		}
	}()
	return nil
}

func (f *failoverRuntime) stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cancel != nil {
		f.cancel()
		<-f.done
		f.cancel = nil
	}
}

func (f *failoverRuntime) orderedVoters() []uint8 {
	order := make([]uint8, 0, voterCount)
	if n := f.node.Load(); n != nil {
		if slot, ok := elected.VoterSlot(n.Leader()); ok {
			order = append(order, slot)
		}
	} else {
		order = append(order, uint8(f.good.Load()))
	}
	for slot := uint8(0); slot < voterCount; slot++ {
		if len(order) == 0 || slot != order[0] {
			order = append(order, slot)
		}
	}
	return order
}

func (f *failoverRuntime) push(ctx context.Context) error {
	if n := f.node.Load(); n != nil && !n.Active() {
		return elected.ErrNotLeader
	}
	if err := f.p.pair.StagePending(f.p.app); err != nil {
		return err
	}
	// Applying other writers' frames splits local edits into more windows, and
	// each takes a round trip to confirm. Drain them instead of pacing at a few
	// per tick, or a distant writer falls steadily behind.
	for range 32 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		w, err := pair.Next(f.p.app)
		if err != nil || w == nil {
			return err
		}
		if err := f.sendWindow(ctx, *w); err != nil {
			return err
		}
		if err := pair.Acknowledge(f.p.app, w.Head); err != nil {
			return err
		}
	}
	return nil
}

func (f *failoverRuntime) sendWindow(ctx context.Context, w pair.Window) error {
	cur, err := f.p.pair.Current(f.p.app)
	if err != nil {
		return err
	}
	if err := cur.ValidateWindow(w); err != nil {
		return err
	}
	var payload []byte
	for _, slot := range f.orderedVoters() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if slot == f.p.config.Slot {
			if n := f.node.Load(); n != nil {
				c, cancel := context.WithTimeout(ctx, 3*time.Second)
				err := n.Submit(c, w)
				cancel()
				if err == nil {
					return nil
				}
			}
			continue
		}
		if payload == nil {
			var err error
			payload, err = json.Marshal(w)
			if err != nil {
				return err
			}
		}
		res, err := f.request(ctx, slot, http.MethodPost, "submit", payload, nil)
		if err != nil {
			continue
		}
		var ack wire.Ack
		if res.StatusCode == http.StatusOK {
			err = decodeElected(io.LimitReader(res.Body, 4096), &ack)
		}
		res.Body.Close()
		if err == nil && ack.Sender == w.Sender && ack.Epoch == w.Epoch && ack.Head == w.Head {
			f.good.Store(uint32(slot))
			return nil
		}
	}
	return elected.ErrNotLeader
}

type feedBatch struct {
	Frames []*elected.Frame `json:"frames"`
}

func (f *failoverRuntime) pull(ctx context.Context) error {
	// Every writer shares this one feed, so drain well past one tick's worth
	// of submissions from a full group.
	for range 16 {
		head, err := pair.FeedCursor(f.p.app)
		if err != nil {
			return err
		}
		frames, err := f.nextFrames(ctx, head)
		if err != nil || len(frames) == 0 {
			return err
		}
		for _, frame := range frames {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := f.p.pair.ApplyFed(ctx, f.p.app, frame.Position, frame.Window, frame.Member); err != nil {
				return err
			}
		}
	}
	return nil
}

func (f *failoverRuntime) nextFrames(ctx context.Context, head int64) ([]*elected.Frame, error) {
	if n := f.node.Load(); n != nil {
		return n.Batch(head)
	}
	found := false
	for _, slot := range f.orderedVoters() {
		res, err := f.request(ctx, slot, http.MethodGet, "feed", nil, url.Values{"after": {strconv.FormatInt(head, 10)}})
		if err != nil {
			continue
		}
		var batch feedBatch
		if res.StatusCode == http.StatusOK {
			err = decodeElected(io.LimitReader(res.Body, wire.Limit*2), &batch)
		}
		res.Body.Close()
		if res.StatusCode == http.StatusNoContent {
			found = true
		}
		if err == nil && len(batch.Frames) > 0 && batch.Frames[0].Position == head+1 {
			return batch.Frames, nil
		}
	}
	if found {
		return nil, nil
	}
	return nil, elected.ErrNotLeader
}

// snapshot sends a member the synced rows as they stand here, so it can follow
// the feed without replaying history the voters no longer hold.
func (f *failoverRuntime) snapshot(e *core.RequestEvent) error {
	slot, err := f.auth(e)
	if err != nil {
		return err
	}
	n := f.node.Load()
	if n == nil {
		return e.Error(http.StatusServiceUnavailable, "Voter not ready.", nil)
	}
	if !activeVoterRequest(e, slot, n) {
		return e.ForbiddenError("That voter identity has been retired.", nil)
	}
	members, err := n.Members()
	if err != nil || int(slot) >= len(members) {
		return e.Error(http.StatusServiceUnavailable, "Replication state unavailable.", nil)
	}
	// Build it completely before sending, so a slow reader does not hold a
	// database read transaction open.
	file, err := os.CreateTemp(f.p.app.DataDir(), ".instance-snapshot-*")
	if err != nil {
		return e.InternalServerError("Snapshot unavailable.", nil)
	}
	defer os.Remove(file.Name())
	defer file.Close()
	m := members[slot]
	err = f.p.pair.Export(e.Request.Context(), f.p.app, m.Node, m.Epoch, file)
	if errors.Is(err, pair.ErrNotYetMember) {
		return e.Error(http.StatusConflict, "This voter has not applied the addition yet.", nil)
	}
	if err != nil {
		f.p.app.Logger().Warn("Instance sync could not build a snapshot", "detail", errorClass(err))
		return e.InternalServerError("Snapshot unavailable.", nil)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return e.InternalServerError("Snapshot unavailable.", nil)
	}
	return e.Stream(http.StatusOK, "application/x-ndjson", file)
}

func (f *failoverRuntime) replaceVoter(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var in struct {
		Old  uint64 `json:"oldID"`
		New  uint64 `json:"newID"`
		Head *int64 `json:"restoredWriterHead"`
	}
	if err := decodeElected(e.Request.Body, &in); err != nil || in.Head == nil || *in.Head < 0 {
		return e.BadRequestError("Expected oldID, newID and restoredWriterHead from the prepared replacement.", nil)
	}
	n := f.node.Load()
	if n == nil || n.Leader() != n.ID() {
		return e.Error(http.StatusConflict, "Send this to the elected hub.", nil)
	}
	oldSlot, oldOK := elected.VoterSlot(in.Old)
	newSlot, newOK := elected.VoterSlot(in.New)
	if !oldOK || !newOK || newSlot != oldSlot || in.New <= in.Old {
		return e.BadRequestError("Old and new IDs must use the same slot, and the new ID must be newer.", nil)
	}
	// A retry after the change landed reports the committed result.
	if n.HasVoter(in.New) && !n.Knows(in.Old) {
		return e.JSON(http.StatusOK, map[string]any{"voterID": in.New})
	}
	if in.Old == n.ID() || !n.HasVoter(in.Old) {
		return e.BadRequestError("Replace another current voter with its new ID.", nil)
	}
	ctx, cancel := context.WithTimeout(e.Request.Context(), 8*time.Second)
	defer cancel()
	if err := n.Replace(ctx, in.Old, in.New, *in.Head); err != nil {
		return e.Error(http.StatusServiceUnavailable, "Replacement not confirmed; check the election status before retrying.", nil)
	}
	return e.JSON(http.StatusOK, map[string]any{"voterID": in.New})
}
