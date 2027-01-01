package elected

import (
	"context"
	"testing"

	"github.com/segz7448/novabase/tests"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

// A checkpoint carries cursors only. A voter may accept one only when its own
// data already contains the discarded prefix.
func TestCheckpointNeedsDurableData(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS _nb_cdc_state(key TEXT PRIMARY KEY,value ANY NOT NULL) STRICT, WITHOUT ROWID`,
		`INSERT OR REPLACE INTO _nb_cdc_state(key,value) VALUES('instance-failover-durable',49)`,
	} {
		if _, err := app.DB().NewQuery(q).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	store, err := open(context.Background(), app, "test-group", []uint64{1, 2, 3}, testMembers())
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	snap := &pb.Snapshot{
		Metadata: &pb.SnapshotMetadata{Index: proto.Uint64(80), Term: proto.Uint64(3), ConfState: &pb.ConfState{Voters: []uint64{1, 2, 3}}},
		Data:     []byte(`{"floor":50,"sources":[0,20,30,0]}`),
	}
	if _, err := open(context.Background(), app, "another-group", []uint64{1, 2, 3}, testMembers()); err == nil {
		t.Fatal("reused consensus state from a different pairing")
	}
	install := func() error {
		tx, err := store.db.BeginTx(store.ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := store.installSnapshot(tx, snap); err != nil {
			return err
		}
		return tx.Commit()
	}
	if install() == nil {
		t.Fatal("fast-forwarded a copy that is missing data")
	}
	if applied, err := store.appliedIndex(); err != nil || applied != 1 {
		t.Fatalf("refused checkpoint changed state: %d %v", applied, err)
	}
	if _, err := app.DB().NewQuery(`UPDATE _nb_cdc_state SET value=50 WHERE key='instance-failover-durable'`).Execute(); err != nil {
		t.Fatal(err)
	}
	if err := install(); err != nil {
		t.Fatal(err)
	}
	if applied, err := store.appliedIndex(); err != nil || applied != 80 {
		t.Fatalf("applied %d %v", applied, err)
	}
}
