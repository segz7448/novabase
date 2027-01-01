package elected

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	raft "go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

// VoterSlot decodes the stable network slot from a consensus identity.
// The original IDs are 1, 2 and 3. A new generation keeps the same low bits.
func VoterSlot(id uint64) (uint8, bool) {
	low := id & 7
	return uint8(low - 1), id <= 1<<53-1 && low >= 1 && low <= fixedSlots
}

func validVoters(ids []uint64) bool {
	if len(ids) != fixedSlots {
		return false
	}
	var seen [fixedSlots]bool
	for _, id := range ids {
		slot, ok := VoterSlot(id)
		if !ok || seen[slot] {
			return false
		}
		seen[slot] = true
	}
	return true
}

func validConf(c *pb.ConfState) bool {
	return validVoters(c.GetVoters()) && (len(c.GetVotersOutgoing()) == 0 || validVoters(c.GetVotersOutgoing())) && len(c.GetLearners()) == 0 && len(c.GetLearnersNext()) == 0
}

type confReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *diskStore) confAt(ctx context.Context, q confReader, index uint64) (*pb.ConfState, error) {
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT raw FROM _nb_instance_raft_conf WHERE i<=? ORDER BY i DESC LIMIT 1`, index).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return s.snapshot.GetMetadata().GetConfState(), nil
	}
	if err != nil {
		return nil, err
	}
	c := &pb.ConfState{}
	if err = proto.Unmarshal(raw, c); err != nil || !validConf(c) {
		return nil, errors.New("invalid persisted consensus configuration")
	}
	return c, nil
}

func (n *Node) ID() uint64         { return n.id }
func (n *Node) VoterIDs() []uint64 { return slices.Clone(n.conf.Load().GetVoters()) }

func (n *Node) Active() bool { return n.HasVoter(n.id) }

func (n *Node) HasVoter(id uint64) bool { return slices.Contains(n.conf.Load().GetVoters(), id) }

func (n *Node) Knows(id uint64) bool {
	c := n.conf.Load()
	return slices.Contains(c.GetVoters(), id) || slices.Contains(c.GetVotersOutgoing(), id)
}

type voterSwap struct {
	Old, New uint64
	Head     int64
}

// Replace changes a slot's Raft ID using joint consensus. The two surviving
// voters are a majority of both configurations. No empty store may start as
// the departed voter or form a quorum without one of the survivors.
func (n *Node) Replace(ctx context.Context, oldID, newID uint64, head int64) error {
	if err := n.request(ctx, proposal{swap: &voterSwap{oldID, newID, head}}); err != nil {
		return err
	}
	return n.wait(ctx, func() (bool, error) {
		c := n.conf.Load()
		return len(c.GetVotersOutgoing()) == 0 && slices.Contains(c.GetVoters(), newID), nil
	})
}

func (n *Node) proposeSwap(s voterSwap) error {
	c := n.conf.Load()
	if s.Old == n.id || !slices.Contains(c.GetVoters(), s.Old) || len(c.GetVotersOutgoing()) > 0 || s.New <= s.Old {
		return errors.New("replacement requires another current voter and a newer ID for its slot")
	}
	if slot, ok := VoterSlot(s.New); !ok || slot != uint8((s.Old&7)-1) {
		return errors.New("replacement ID is out of range")
	}
	slot, _ := VoterSlot(s.Old)
	if head, err := n.WriterHead(slot); err != nil || head != s.Head {
		return errors.New("source advanced beyond the restored writer head; fence it and rebuild from a current copy")
	}
	return n.raw.ProposeConfChange(&pb.ConfChangeV2{
		Transition: pb.ConfChangeTransition_ConfChangeTransitionJointImplicit.Enum(),
		Changes: []*pb.ConfChangeSingle{
			{Type: pb.ConfChangeType_ConfChangeRemoveNode.Enum(), NodeId: proto.Uint64(s.Old)},
			{Type: pb.ConfChangeType_ConfChangeAddNode.Enum(), NodeId: proto.Uint64(s.New)},
		},
	})
}

// Raft mutates its in-memory configuration once, before retrying the single
// durable SQL transaction that saves both the conf history and applied index.
// If that transaction never lands, restart replays the same committed entry.
func (n *Node) applyConfiguration(r raft.Ready) (map[uint64]*pb.ConfState, *pb.ConfState, error) {
	var latest *pb.ConfState
	var states map[uint64]*pb.ConfState
	if !raft.IsEmptySnap(r.Snapshot) {
		latest = r.Snapshot.GetMetadata().GetConfState()
	}
	for _, e := range r.CommittedEntries {
		if e.GetType() != pb.EntryConfChangeV2 {
			continue
		}
		cc := &pb.ConfChangeV2{}
		if err := proto.Unmarshal(e.GetData(), cc); err != nil {
			return nil, nil, err
		}
		latest = n.raw.ApplyConfChange(cc)
		if !validConf(latest) {
			return nil, nil, errors.New("unexpected consensus configuration")
		}
		if states == nil {
			states = make(map[uint64]*pb.ConfState)
		}
		states[e.GetIndex()] = latest
	}
	return states, latest, nil
}
