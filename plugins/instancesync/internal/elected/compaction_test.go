package elected

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/segz7448/novabase/plugins/instancesync/internal/pair"
	"github.com/segz7448/novabase/tests"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

type cluster struct {
	t     *testing.T
	apps  []*tests.TestApp
	mu    sync.Mutex
	nodes [3]*Node
}

func (c *cluster) node(i int) *Node { c.mu.Lock(); defer c.mu.Unlock(); return c.nodes[i] }

func (c *cluster) start(i int) {
	c.t.Helper()
	n, err := Start(context.Background(), c.apps[i], uint64(i+1), "test-group", []uint64{1, 2, 3}, testMembers(), func(to uint64, raw []byte) bool {
		target := c.node(int(to - 1))
		if target == nil {
			return false
		}
		m := &pb.Message{}
		if proto.Unmarshal(raw, m) != nil {
			return false
		}
		return target.Step(context.Background(), m) == nil
	})
	if err != nil {
		c.t.Fatal(err)
	}
	c.mu.Lock()
	c.nodes[i] = n
	c.mu.Unlock()
}

func (c *cluster) stop(i int) {
	n := c.node(i)
	c.mu.Lock()
	c.nodes[i] = nil
	c.mu.Unlock()
	n.Stop()
}

func (c *cluster) until(what string, ok func() bool) {
	c.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			c.t.Fatal("timed out: " + what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (c *cluster) leader() (out *Node) {
	c.until("election", func() bool {
		for i := range 3 {
			if n := c.node(i); n != nil && n.Leader() == uint64(i+1) {
				out = n
				return true
			}
		}
		return false
	})
	return out
}

// retry repeats a request across elections, as the writers do.
func (c *cluster) retry(what string, fn func(ctx context.Context, n *Node) error) {
	c.t.Helper()
	c.until(what, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return fn(ctx, c.leader()) == nil
	})
}

func (c *cluster) count(i int, table string) (n int) {
	c.t.Helper()
	if err := c.node(i).store.pool.NewQuery("SELECT count(*) FROM " + table).Row(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}

func TestBoundedRelayLog(t *testing.T) {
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
	var writerHead int64
	write := func(count int) {
		t.Helper()
		for range count {
			w := pair.Window{Slot: 3, Sender: testMembers()[3].Node, Epoch: testMembers()[3].Epoch, After: writerHead, Head: writerHead + 1}
			c.retry("submit", func(ctx context.Context, n *Node) error { return n.Submit(ctx, w) })
			writerHead++
		}
	}
	ack := func(position int64, slots ...uint8) {
		t.Helper()
		for _, slot := range slots {
			c.retry("ack", func(ctx context.Context, n *Node) error { return n.Ack(ctx, slot, position) })
		}
	}

	// Nothing may be discarded until every enrolled copy has confirmed it,
	// including the non-voting writer in slot 3.
	write(100)
	ack(100, 0, 1, 2)
	for i := range 3 {
		c.until("replicate", func() bool { return c.count(i, "_nb_instance_raft_feed") == 100 })
	}
	ack(90, 3)
	for i := range 3 {
		c.until("compaction", func() bool { return c.count(i, "_nb_instance_raft_feed") == 10 })
		if f, err := c.node(i).Next(90); err != nil || f == nil || f.Position != 91 {
			t.Fatalf("voter %d lost a frame a copy still needs: %v %v", i, f, err)
		}
		if _, err := c.node(i).Next(3); !errors.Is(err, ErrCompacted) {
			t.Fatalf("voter %d did not report a discarded position: %v", i, err)
		}
	}
	if err := c.leader().Ack(context.Background(), 3, 1000); err == nil {
		t.Fatal("accepted an acknowledgment past the feed")
	}

	// A voter that is down holds the floor. It catches up from the retained
	// log after restart, even though the others moved on.
	ack(100, 3)
	down := -1
	for i := range 3 {
		if c.node(i) == c.leader() {
			down = i
		}
	}
	c.stop(down)
	write(60)
	var up []uint8
	for slot := range uint8(4) {
		if int(slot) != down {
			up = append(up, slot)
		}
	}
	ack(160, up...)
	for i := range 3 {
		if i != down {
			if n := c.count(i, "_nb_instance_raft_feed"); n < 60 {
				t.Fatalf("discarded frames an offline copy needs: %d left", n)
			}
		}
	}
	c.start(down)
	c.until("catch up", func() bool {
		f, err := c.node(down).Next(159)
		return err == nil && f != nil && f.Position == 160
	})
	ack(160, uint8(down))
	for i := range 3 {
		c.until("cleanup after return", func() bool {
			return c.count(i, "_nb_instance_raft_feed") == 0 && c.count(i, "_nb_instance_raft_log") < 16
		})
	}

	// Full restart from a compacted log keeps the writer's receipt, so a
	// repeated window is not relayed twice and new ones still commit.
	for i := range 3 {
		c.stop(i)
	}
	for i := range 3 {
		c.start(i)
	}
	c.retry("duplicate", func(ctx context.Context, n *Node) error {
		return n.Submit(ctx, pair.Window{Slot: 3, Sender: testMembers()[3].Node, Epoch: testMembers()[3].Epoch, After: 159, Head: 160})
	})
	write(3)
	for i := range 3 {
		c.until("after restart", func() bool { return c.count(i, "_nb_instance_raft_feed") == 3 })
		if head, err := c.node(i).WriterHead(3); err != nil || head != 163 {
			t.Fatalf("voter %d writer head %d %v", i, head, err)
		}
	}
}

func testMembers() []pair.Member {
	var out []pair.Member
	for i := range 4 {
		out = append(out, pair.Member{Node: fmt.Sprintf("test-member-node-%d", i), Epoch: fmt.Sprintf("test-member-epoch-%d", i)})
	}
	return out
}
