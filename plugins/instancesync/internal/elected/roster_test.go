package elected

import (
	"context"
	"errors"
	"testing"

	"github.com/segz7448/novabase/plugins/instancesync/internal/pair"
	"github.com/segz7448/novabase/tests"
)

func TestMembersChangeWhileRunning(t *testing.T) {
	c := &cluster{t: t}
	for range 3 {
		app, err := tests.NewTestApp()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(app.Cleanup)
		c.apps = append(c.apps, app)
	}
	for i := range 3 {
		c.start(i)
	}
	t.Cleanup(func() {
		for i := range 3 {
			if c.node(i) != nil {
				c.stop(i)
			}
		}
	})
	heads := map[uint8]int64{}
	window := func(slot uint8, m pair.Member) pair.Window {
		return pair.Window{Slot: slot, Sender: m.Node, Epoch: m.Epoch, After: heads[slot], Head: heads[slot] + 1}
	}
	write := func(slot uint8, m pair.Member, count int) {
		t.Helper()
		for range count {
			w := window(slot, m)
			c.retry("submit", func(ctx context.Context, n *Node) error { return n.Submit(ctx, w) })
			heads[slot]++
		}
	}
	change := func(in pair.MemberChange) (position int64) {
		t.Helper()
		c.retry("change", func(ctx context.Context, n *Node) (err error) {
			position, err = n.Change(ctx, in)
			return err
		})
		return position
	}
	refused := func(why string, in pair.MemberChange) {
		t.Helper()
		if _, err := c.leader().Change(context.Background(), in); !errors.Is(err, ErrMembership) {
			t.Fatalf("%s was not refused: %v", why, err)
		}
	}
	ack := func(position int64, slots ...uint8) {
		t.Helper()
		for _, slot := range slots {
			c.retry("ack", func(ctx context.Context, n *Node) error { return n.Ack(ctx, slot, position) })
		}
	}
	first := testMembers()[3]
	joined := pair.Member{Node: "test-member-node-x", Epoch: "test-member-epoch-x"}

	refused("removing a voter", pair.MemberChange{Slot: 1, Remove: true})
	refused("taking a used slot", pair.MemberChange{Slot: 3, Node: joined.Node, Epoch: joined.Epoch})
	refused("reusing a live name", pair.MemberChange{Slot: 4, Node: first.Node, Epoch: joined.Epoch})
	refused("removing an empty slot", pair.MemberChange{Slot: 5, Remove: true})
	refused("a ninth slot", pair.MemberChange{Slot: 8, Node: joined.Node, Epoch: joined.Epoch})
	if err := c.leader().Submit(context.Background(), window(4, joined)); !errors.Is(err, ErrMembership) {
		t.Fatalf("accepted a writer that never joined: %v", err)
	}

	write(3, first, 20)
	join := change(pair.MemberChange{Slot: 4, Node: joined.Node, Epoch: joined.Epoch})
	if join != 21 {
		t.Fatalf("join position %d", join)
	}
	write(4, joined, 20)
	// Everyone else has confirmed everything; the new copy holds the rest.
	ack(41, 0, 1, 2, 3)
	for i := range 3 {
		c.until("retain after join point", func() bool { return c.count(i, "_nb_instance_raft_feed") == 20 })
	}

	// Removing a copy that stopped confirming releases what it held, and the
	// removal itself is the only frame the others still have to confirm.
	gone := change(pair.MemberChange{Slot: 4, Remove: true})
	for i := range 3 {
		c.until("release", func() bool { return c.count(i, "_nb_instance_raft_feed") == 1 })
		f, err := c.node(i).Next(gone - 1)
		if err != nil || f == nil || f.Member == nil || !f.Member.Remove || f.Member.Slot != 4 {
			t.Fatalf("voter %d removal frame: %+v %v", i, f, err)
		}
	}
	if err := c.leader().Submit(context.Background(), window(4, joined)); !errors.Is(err, ErrMembership) {
		t.Fatalf("accepted a removed writer: %v", err)
	}
	refused("reusing a retired epoch", pair.MemberChange{Slot: 4, Node: joined.Node, Epoch: joined.Epoch})

	// Restart from the compacted log: the removal and the used epochs persist,
	// and the slot can be filled again with a fresh sequence.
	ack(gone, 0, 1, 2, 3)
	write(3, first, 20)
	ack(gone+20, 0, 1, 2, 3)
	for i := range 3 {
		c.until("drain", func() bool { return c.count(i, "_nb_instance_raft_feed") == 0 })
	}
	for i := range 3 {
		c.stop(i)
	}
	for i := range 3 {
		c.start(i)
	}
	c.leader()
	refused("reusing a retired epoch after restart", pair.MemberChange{Slot: 4, Node: joined.Node, Epoch: joined.Epoch})
	again := pair.Member{Node: joined.Node, Epoch: "test-member-epoch-y"}
	change(pair.MemberChange{Slot: 4, Node: again.Node, Epoch: again.Epoch})
	heads[4] = 0
	write(4, again, 2)
	for i := range 3 {
		members, err := c.node(i).Members()
		if err != nil || members[4] != again || members[3] != first {
			t.Fatalf("voter %d members %v %v", i, members, err)
		}
	}
}
