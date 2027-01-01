package elected

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"sync/atomic"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/instancesync/internal/pair"
	raft "go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

var ErrNotLeader = errors.New("elected hub is unavailable on this instance")

const Tick = 100 * time.Millisecond

// Node is a voter. Its one event loop owns all Raft methods and durable writes.
// send must enqueue bounded work and return without waiting on the network.
type Node struct {
	id       uint64
	app      core.App
	store    *diskStore
	raw      *raft.RawNode
	input    chan *pb.Message
	proposal chan proposal
	outgoing func(to uint64, raw []byte) bool
	leader   atomic.Uint64
	conf     atomic.Pointer[pb.ConfState]
	done     chan struct{}
	cancel   context.CancelFunc
}

type proposal struct {
	data  []byte
	swap  *voterSwap
	reply chan error
}

func Start(ctx context.Context, app core.App, id uint64, binding string, voters []uint64, members []pair.Member, send func(uint64, []byte) bool, beforeStart ...func() error) (*Node, error) {
	ctx, cancel := context.WithCancel(ctx)
	store, err := open(ctx, app, binding, voters, members)
	if err != nil {
		cancel()
		return nil, err
	}
	fail := func(err error) (*Node, error) { store.close(); cancel(); return nil, err }
	if err := store.bindID(id); err != nil {
		return fail(err)
	}
	index, err := store.appliedIndex()
	if err != nil {
		return fail(err)
	}
	raw, err := raft.NewRawNode(&raft.Config{ID: id, Storage: store, Applied: index, ElectionTick: 10, HeartbeatTick: 2,
		CheckQuorum: true, PreVote: true, DisableProposalForwarding: true, MaxSizePerMsg: 17 << 20, MaxInflightMsgs: 4, MaxInflightBytes: 32 << 20,
		MaxUncommittedEntriesSize: 32 << 20, MaxCommittedSizePerReady: 24 << 20,
		// The library narrates every election step. Failures that stop a
		// voter are logged by the loop below.
		Logger: &raft.DefaultLogger{Logger: log.New(io.Discard, "", 0)}})
	if err != nil {
		return fail(err)
	}
	n := &Node{id: id, app: app, store: store, raw: raw, input: make(chan *pb.Message, 32), proposal: make(chan proposal), outgoing: send, done: make(chan struct{}), cancel: cancel}
	_, conf, err := store.InitialState()
	if err != nil {
		return fail(err)
	}
	n.conf.Store(conf)
	for _, fence := range beforeStart {
		if err := fence(); err != nil {
			return fail(err)
		}
	}
	go n.loop(ctx)
	return n, nil
}

func (n *Node) loop(ctx context.Context) {
	defer close(n.done)
	defer n.store.close()
	defer n.leader.Store(0)
	ticker := time.NewTicker(Tick)
	defer ticker.Stop()
	for ctx.Err() == nil {
		for n.raw.HasReady() {
			ready := n.raw.Ready()
			if !n.persist(ctx, "consensus state could not be saved", func() error { return n.store.saveReady(ready) }) {
				return
			}
			for _, m := range ready.Messages {
				raw, err := proto.Marshal(m)
				sent := err == nil && n.outgoing(m.GetTo(), raw)
				if !sent {
					n.raw.ReportUnreachable(m.GetTo())
				}
				if m.GetType() == pb.MsgSnap {
					// Without this report a follower stays paused forever. A lost
					// checkpoint is offered again after the next heartbeat.
					status := raft.SnapshotFinish
					if !sent {
						status = raft.SnapshotFailure
					}
					n.raw.ReportSnapshot(m.GetTo(), status)
				}
			}
			changes, latest, err := n.applyConfiguration(ready)
			if err != nil {
				n.app.Logger().Error("Instance voter stopped", "error", err.Error())
				return
			}
			if !n.persist(ctx, "a committed entry could not be applied", func() error { return n.store.apply(ready.CommittedEntries, changes) }) {
				return
			}
			if latest != nil {
				n.conf.Store(latest)
			}
			n.raw.Advance(ready)
		}
		n.leader.Store(n.raw.BasicStatus().Lead)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n.raw.Tick()
		case m := <-n.input:
			_ = n.raw.Step(m) // retry of messages for an earlier term is normal
		case req := <-n.proposal:
			if n.raw.BasicStatus().RaftState != raft.StateLeader {
				req.reply <- ErrNotLeader
				continue
			}
			if req.swap != nil {
				req.reply <- n.proposeSwap(*req.swap)
			} else {
				req.reply <- n.raw.Propose(req.data)
			}
		}
	}
}

// persist retries a rolled-back write until it lands or the node stops. The
// voter sends nothing meanwhile, so the others elect around a stuck disk, and
// a brief lock or full disk does not retire this voter until restart.
func (n *Node) persist(ctx context.Context, what string, write func() error) bool {
	delay := 50 * time.Millisecond
	var lastLog time.Time
	for ctx.Err() == nil {
		err := write()
		if err == nil {
			return true
		}
		if ctx.Err() == nil && time.Since(lastLog) >= time.Minute {
			n.app.Logger().Error("Instance failover voter is waiting: "+what, "error", err.Error())
			lastLog = time.Now()
		}
		n.leader.Store(0)
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
		delay = min(delay*2, 2*time.Second)
	}
	return false
}

func (n *Node) Stop()          { n.cancel(); <-n.done }
func (n *Node) Leader() uint64 { return n.leader.Load() }

func (n *Node) Step(ctx context.Context, m *pb.Message) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-n.done:
		return ErrNotLeader
	case n.input <- m:
		return nil
	}
}

func (n *Node) WriterHead(slot uint8) (head int64, err error) {
	err = n.store.pool.NewQuery(`SELECT coalesce((SELECT head FROM _nb_instance_raft_sources WHERE slot={:s}),0)`).Bind(dbx.Params{"s": slot}).Row(&head)
	return
}

// Submit returns success only after that writer's window is committed by a
// quorum and applied. Never acknowledge a pending proposal or a local write.
func (n *Node) Submit(ctx context.Context, w pair.Window) error {
	if n.Leader() != n.id {
		return ErrNotLeader
	}
	if ok, err := n.isMember(w.Slot, w.Sender, w.Epoch); err != nil || !ok {
		if err == nil {
			err = ErrMembership
		}
		return err
	}
	head, err := n.WriterHead(w.Slot)
	if err != nil {
		return err
	}
	if head >= w.Head {
		return nil
	}
	if w.After != head || w.Head <= w.After || w.Head-w.After != 1 {
		return errors.New("gap in writer's relay sequence")
	}
	payload, err := json.Marshal(w)
	if err != nil {
		return err
	}
	data, err := json.Marshal(relayCommand{Slot: w.Slot, After: w.After, Head: w.Head, Window: payload, Sender: w.Sender, Epoch: w.Epoch})
	if err != nil {
		return err
	}
	if err = n.propose(ctx, data); err != nil {
		return err
	}
	return n.wait(ctx, func() (bool, error) {
		head, err := n.WriterHead(w.Slot)
		return head >= w.Head, err
	})
}

// ErrCompacted means every enrolled copy had durably applied the requested
// position, so the asker must be running from an older restore.
var ErrCompacted = errors.New("relay position was already discarded")

func (n *Node) receipt(slot uint8) (position int64, err error) {
	err = n.store.pool.NewQuery(`SELECT coalesce((SELECT position FROM _nb_instance_raft_receipts WHERE slot={:s}),0)`).Bind(dbx.Params{"s": slot}).Row(&position)
	return
}

// Ack records that a copy has durably applied the feed up to position. It
// succeeds only once a quorum has committed that fact.
func (n *Node) Ack(ctx context.Context, slot uint8, position int64) error {
	if n.Leader() != n.id {
		return ErrNotLeader
	}
	have, err := n.receipt(slot)
	if err != nil || have >= position {
		return err
	}
	var head int64
	if err = n.store.pool.NewQuery(`SELECT head FROM _nb_instance_raft_progress WHERE id=1`).Row(&head); err != nil {
		return err
	}
	if position > head {
		return errors.New("acknowledgment beyond the committed feed")
	}
	data, err := json.Marshal(relayCommand{Slot: slot, Receipt: position})
	if err != nil {
		return err
	}
	if err = n.propose(ctx, data); err != nil {
		return err
	}
	return n.wait(ctx, func() (bool, error) {
		have, err := n.receipt(slot)
		return have >= position, err
	})
}

func (n *Node) propose(ctx context.Context, data []byte) error {
	return n.request(ctx, proposal{data: data})
}

func (n *Node) request(ctx context.Context, req proposal) error {
	req.reply = make(chan error, 1)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-n.done:
		return ErrNotLeader
	case n.proposal <- req:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-n.done:
		return ErrNotLeader
	case err := <-req.reply:
		return err
	}
}

func (n *Node) wait(ctx context.Context, done func() (bool, error)) error {
	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()
	for {
		ok, err := done()
		if err != nil || ok {
			return err
		}
		if n.Leader() != n.id {
			return ErrNotLeader
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-n.done:
			return ErrNotLeader
		case <-ticker.C:
		}
	}
}

// Next reads a committed frame; it never exposes an uncommitted Raft entry.
func (n *Node) Next(after int64) (*Frame, error) {
	var raw []byte
	var member bool
	var f Frame
	err := n.store.pool.NewQuery(`SELECT position,member,window FROM _nb_instance_raft_feed WHERE position={:a}+1`).Bind(dbx.Params{"a": after}).Row(&f.Position, &member, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		var floor int64
		if err = n.store.pool.NewQuery(`SELECT floor FROM _nb_instance_raft_progress WHERE id=1`).Row(&floor); err != nil {
			return nil, err
		}
		if after < floor {
			return nil, ErrCompacted
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if member {
		f.Member = &pair.MemberChange{}
		err = json.Unmarshal(raw, f.Member)
	} else {
		err = json.Unmarshal(raw, &f.Window)
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// Relay describes what this voter still holds for the group.
type Relay struct {
	Head           int64   `json:"head"`
	Discarded      int64   `json:"discardedThrough"`
	Confirmed      []int64 `json:"confirmedBySlot"`
	ConfirmedFloor int64   `json:"confirmedFloor"`
}

func (n *Node) Relay() (out Relay, err error) {
	var rows []struct {
		Head     int64 `db:"head"`
		Floor    int64 `db:"floor"`
		Slot     int   `db:"slot"`
		Position int64 `db:"position"`
	}
	// One statement gives every counter the same SQLite read snapshot,
	// including membership and receipts changing while the page loads.
	if err = n.store.pool.NewQuery(`SELECT p.head,p.floor,coalesce(r.slot,-1) AS slot,coalesce(r.position,-1) AS position
		FROM _nb_instance_raft_progress p LEFT JOIN _nb_instance_raft_receipts r ON true WHERE p.id=1 ORDER BY r.slot`).All(&rows); err != nil {
		return out, err
	}
	if len(rows) == 0 {
		return out, errors.New("relay progress missing")
	}
	out.Head, out.Discarded = rows[0].Head, rows[0].Floor
	out.ConfirmedFloor = out.Head
	for _, r := range rows {
		if r.Slot < 0 {
			continue
		}
		for len(out.Confirmed) < r.Slot {
			out.Confirmed = append(out.Confirmed, -1) // no member in this slot
		}
		out.Confirmed = append(out.Confirmed, r.Position)
		out.ConfirmedFloor = min(out.ConfirmedFloor, r.Position)
	}
	return out, nil
}

const (
	batchFrames = 64
	batchBytes  = 8 << 20
)

// Batch returns the committed frames that follow after, oldest first. A distant
// copy gets many per round trip. One oversized frame still travels alone.
func (n *Node) Batch(after int64) ([]*Frame, error) {
	rows, err := n.store.pool.NewQuery(`SELECT position,member,window FROM _nb_instance_raft_feed WHERE position>{:a} ORDER BY position LIMIT {:l}`).
		Bind(dbx.Params{"a": after, "l": batchFrames}).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Frame
	size := 0
	for rows.Next() {
		var f Frame
		var member bool
		var raw []byte
		if err := rows.Scan(&f.Position, &member, &raw); err != nil {
			return nil, err
		}
		size += len(raw)
		if f.Position != after+1+int64(len(out)) || len(out) > 0 && size > batchBytes {
			break
		}
		if member {
			f.Member = &pair.MemberChange{}
			err = json.Unmarshal(raw, f.Member)
		} else {
			err = json.Unmarshal(raw, &f.Window)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, &f)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		// Tell "nothing new" apart from "already discarded".
		_, err := n.Next(after)
		return nil, err
	}
	return out, nil
}
