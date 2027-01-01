package elected

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"

	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

func (s *diskStore) bindID(id uint64) error {
	// A new generation must have been prepared from a surviving voter. An
	// existing directory can never be started under a second Raft identity.
	if id <= fixedSlots {
		if _, err := s.db.ExecContext(s.ctx, `INSERT OR IGNORE INTO _nb_instance_raft_meta(key,raw) VALUES('local-id',?)`, idBytes(id)); err != nil {
			return err
		}
	}
	var found []byte
	if err := s.db.QueryRowContext(s.ctx, `SELECT raw FROM _nb_instance_raft_meta WHERE key='local-id'`).Scan(&found); err != nil {
		return err
	}
	if string(found) != string(idBytes(id)) {
		return errors.New("consensus database belongs to a different voter ID")
	}
	return nil
}

func idBytes(id uint64) []byte { return strconv.AppendUint(nil, id, 10) }

type Seed struct {
	OldID uint64 `json:"oldID"`
	NewID uint64 `json:"newID"`
	Floor int64  `json:"discardedPosition"`
	Head  int64  `json:"restoredWriterHead"`
}

// PrepareSeed detaches a PRIVATE, offline copy of a surviving voter's SQLite
// store and gives it a new ID. It cannot vote until the live quorum admits it.
// Only the committed/applied prefix is copied; the donor's vote is never copied.
func PrepareSeed(ctx context.Context, path, binding string, donor, target uint8, generation uint64) (out Seed, err error) {
	u := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=rw&_pragma=journal_mode(DELETE)&_pragma=synchronous(FULL)"}).String()
	db, err := sql.Open("sqlite", u)
	if err != nil {
		return out, err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return out, err
	}
	defer conn.Close()
	s := &diskStore{ctx: ctx, db: conn, snapshot: &pb.Snapshot{Metadata: &pb.SnapshotMetadata{Index: proto.Uint64(1), Term: proto.Uint64(1), ConfState: &pb.ConfState{Voters: []uint64{1, 2, 3}}}}}
	var bound, donorRaw, snap []byte
	if err = conn.QueryRowContext(ctx, `SELECT (SELECT raw FROM _nb_instance_raft_meta WHERE key='binding'), (SELECT raw FROM _nb_instance_raft_meta WHERE key='local-id'), coalesce((SELECT raw FROM _nb_instance_raft_meta WHERE key='snapshot'),x'')`).Scan(&bound, &donorRaw, &snap); err != nil {
		return out, err
	}
	if string(bound) != binding || donor == target {
		return out, errors.New("choose another member of the same group as the seed source")
	}
	if len(snap) > 0 {
		if err = proto.Unmarshal(snap, s.snapshot); err != nil {
			return out, err
		}
	}
	applied, err := s.appliedIndex()
	if err != nil {
		return out, err
	}
	conf, err := s.confAt(ctx, conn, applied)
	if err != nil {
		return out, err
	}
	donorID, err := strconv.ParseUint(string(donorRaw), 10, 64)
	if slot, ok := VoterSlot(donorID); err != nil || !ok || slot != donor || !validConf(conf) || len(conf.GetVotersOutgoing()) != 0 || !slices.Contains(conf.GetVoters(), donorID) {
		return out, errors.New("seed source must be an active voter with a settled configuration")
	}
	for _, id := range conf.GetVoters() {
		if slot, _ := VoterSlot(id); slot == target {
			out.OldID = id
		}
	}
	if out.OldID == 0 || generation == 0 || generation > ((1<<53-1)-out.OldID)/8 {
		return out, errors.New("cannot assign this replacement voter generation")
	}
	out.NewID = out.OldID + generation*8
	term, err := s.Term(applied)
	if err != nil {
		return out, err
	}
	hard, err := proto.Marshal(&pb.HardState{Term: proto.Uint64(term), Commit: proto.Uint64(applied)})
	if err != nil {
		return out, err
	}
	if err = conn.QueryRowContext(ctx, `SELECT floor,coalesce((SELECT head FROM _nb_instance_raft_sources WHERE slot=?),0) FROM _nb_instance_raft_progress WHERE id=1`, target).Scan(&out.Floor, &out.Head); err != nil {
		return out, err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`DELETE FROM _nb_instance_raft_log WHERE i>?`, applied); err != nil {
		return out, err
	}
	if _, err = tx.Exec(`UPDATE _nb_instance_raft_meta SET raw=? WHERE key='local-id'`, idBytes(out.NewID)); err != nil {
		return out, err
	}
	if _, err = tx.Exec(`INSERT INTO _nb_instance_raft_meta(key,raw) VALUES('hard',?) ON CONFLICT(key) DO UPDATE SET raw=excluded.raw`, hard); err != nil {
		return out, err
	}
	return out, tx.Commit()
}
