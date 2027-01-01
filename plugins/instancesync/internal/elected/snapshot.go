package elected

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

// The snapshot never contains collection rows or file bytes. It replaces a
// log prefix already applied durably on every enrolled copy. Edits past that
// point remain in the normal log and feed.
type relayCheckpoint struct {
	Floor   int64   `json:"floor"`
	Sources []int64 `json:"sources"`
}

const compactEvery = 16

func (s *diskStore) checkpoint(snap *pb.Snapshot) (relayCheckpoint, error) {
	if len(snap.GetData()) == 0 {
		return relayCheckpoint{Sources: make([]int64, s.count)}, nil
	}
	var c relayCheckpoint
	err := json.Unmarshal(snap.GetData(), &c)
	if err != nil || c.Floor < 0 || len(c.Sources) != s.count {
		return relayCheckpoint{}, errors.New("invalid relay checkpoint")
	}
	for _, h := range c.Sources {
		if h < 0 {
			return relayCheckpoint{}, errors.New("negative source cursor in checkpoint")
		}
	}
	return c, nil
}

func (s *diskStore) compact(tx *sql.Tx) (*pb.Snapshot, error) {
	var floor, minAck int64
	if err := tx.QueryRow(`SELECT floor,(SELECT min(position) FROM _nb_instance_raft_receipts) FROM _nb_instance_raft_progress WHERE id=1`).Scan(&floor, &minAck); err != nil {
		return nil, err
	}
	if minAck-floor < compactEvery {
		return nil, nil
	}
	var index, term uint64
	if err := tx.QueryRow(`SELECT f.idx,l.t FROM _nb_instance_raft_feed f JOIN _nb_instance_raft_log l ON l.i=f.idx WHERE f.position=?`, minAck).Scan(&index, &term); err != nil {
		return nil, err
	}
	c, err := s.checkpoint(s.snapshot)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT slot,max(head) FROM _nb_instance_raft_feed WHERE position<=? GROUP BY slot`, minAck)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var slot int
		var head int64
		if err = rows.Scan(&slot, &head); err != nil || slot < 0 || slot >= s.count {
			rows.Close()
			return nil, errors.New("invalid slot in committed relay")
		}
		c.Sources[slot] = max(c.Sources[slot], head)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	c.Floor = minAck
	data, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	snap := &pb.Snapshot{Metadata: &pb.SnapshotMetadata{Index: proto.Uint64(index), Term: proto.Uint64(term), ConfState: &pb.ConfState{Voters: s.members}}, Data: data}
	if err = writeSnapshot(tx, snap); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(`DELETE FROM _nb_instance_raft_feed WHERE position<=?`, minAck); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(`DELETE FROM _nb_instance_raft_log WHERE i<=?`, index); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(`UPDATE _nb_instance_raft_progress SET floor=? WHERE id=1`, minAck); err != nil {
		return nil, err
	}
	return snap, nil
}

func writeSnapshot(tx *sql.Tx, snap *pb.Snapshot) error {
	raw, err := proto.Marshal(snap)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO _nb_instance_raft_meta(key,raw) VALUES('snapshot',?) ON CONFLICT(key) DO UPDATE SET raw=excluded.raw`, raw)
	return err
}

// A restored voter may use a checkpoint only if its own application database
// has already durably applied that prefix. Otherwise it must be recovered with
// a verified baseline, never silently fast-forwarded.
func (s *diskStore) installSnapshot(tx *sql.Tx, snap *pb.Snapshot) error {
	m := snap.GetMetadata()
	if !slices.Equal(m.GetConfState().GetVoters(), s.members) || m.GetIndex() < s.snapshot.GetMetadata().GetIndex() {
		return errors.New("unexpected quorum or index in checkpoint")
	}
	c, err := s.checkpoint(snap)
	if err != nil {
		return err
	}
	var appFloor int64
	if err = s.app.ConcurrentDB().NewQuery(`SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-failover-durable'`).Row(&appFloor); err != nil {
		return err
	}
	if appFloor < c.Floor {
		return errors.New("local data does not have the durable relay prefix")
	}
	if err = writeSnapshot(tx, snap); err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM _nb_instance_raft_log; DELETE FROM _nb_instance_raft_sources; DELETE FROM _nb_instance_raft_feed;`); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE _nb_instance_raft_progress SET head=?,floor=? WHERE id=1`, c.Floor, c.Floor); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE _nb_instance_raft_receipts SET position=?`, c.Floor); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE _nb_instance_raft_applied SET i=? WHERE singleton=1`, m.GetIndex()); err != nil {
		return err
	}
	for slot, head := range c.Sources {
		if head > 0 {
			if _, err = tx.Exec(`INSERT INTO _nb_instance_raft_sources(slot,head) VALUES(?,?)`, slot, head); err != nil {
				return err
			}
		}
	}
	return nil
}
