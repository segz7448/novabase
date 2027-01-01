package elected

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/instancesync/internal/pair"
	raft "go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

// FileName holds consensus state, apart from data.db on purpose. The voter
// commits often from its own connection; inside data.db those commits would
// invalidate open app transactions, which then retry a stale snapshot while
// holding the only app writer.
const FileName = "instance_raft.db"

// diskStore owns one FULL-sync connection for the Raft event loop. Other
// goroutines read through the pool.
type diskStore struct {
	ctx      context.Context
	app      core.App
	pool     *dbx.DB
	db       *sql.Conn
	initial  []pair.Member
	snapshot *pb.Snapshot
}

func open(ctx context.Context, app core.App, binding string, members []uint64, initial []pair.Member) (*diskStore, error) {
	pool, err := core.DefaultDBConnect(filepath.Join(app.DataDir(), FileName))
	if err != nil {
		return nil, err
	}
	pool.DB().SetMaxOpenConns(4)
	conn, err := pool.DB().Conn(ctx)
	if err != nil {
		pool.Close()
		return nil, err
	}
	fail := func(err error) (*diskStore, error) {
		conn.Close()
		pool.Close()
		return nil, err
	}
	// The app may have moved data.db checkpoints off the write path. Nothing
	// else checkpoints this file, so keep SQLite's automatic checkpoint.
	if _, err = conn.ExecContext(ctx, `PRAGMA synchronous=FULL; PRAGMA wal_autocheckpoint=1000`); err != nil {
		return fail(err)
	}
	var sync int
	if err = conn.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&sync); err != nil || sync < 2 {
		return fail(errors.New("elected hub requires FULL-sync consensus storage"))
	}
	_, err = conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS _nb_instance_raft_log(i INTEGER PRIMARY KEY,t INTEGER NOT NULL,raw BLOB NOT NULL) STRICT;
 CREATE TABLE IF NOT EXISTS _nb_instance_raft_conf(i INTEGER PRIMARY KEY,raw BLOB NOT NULL) STRICT;
 CREATE TABLE IF NOT EXISTS _nb_instance_raft_meta(key TEXT PRIMARY KEY,raw BLOB NOT NULL) STRICT;
 CREATE TABLE IF NOT EXISTS _nb_instance_raft_applied(singleton INTEGER PRIMARY KEY CHECK(singleton=1),i INTEGER NOT NULL) STRICT;
 INSERT OR IGNORE INTO _nb_instance_raft_applied(singleton,i) VALUES(1,1);
 CREATE TABLE IF NOT EXISTS _nb_instance_raft_sources(slot INTEGER PRIMARY KEY,head INTEGER NOT NULL) STRICT;
 CREATE TABLE IF NOT EXISTS _nb_instance_raft_feed(position INTEGER PRIMARY KEY,idx INTEGER NOT NULL,slot INTEGER NOT NULL,head INTEGER NOT NULL,member INTEGER NOT NULL,window BLOB NOT NULL) STRICT;
 CREATE TABLE IF NOT EXISTS _nb_instance_raft_members(slot INTEGER PRIMARY KEY,node TEXT NOT NULL,epoch TEXT NOT NULL) STRICT;
 CREATE TABLE IF NOT EXISTS _nb_instance_raft_epochs(epoch TEXT PRIMARY KEY) STRICT;
 CREATE TABLE IF NOT EXISTS _nb_instance_raft_progress(id INTEGER PRIMARY KEY CHECK(id=1),head INTEGER NOT NULL,floor INTEGER NOT NULL) STRICT;
 INSERT OR IGNORE INTO _nb_instance_raft_progress VALUES(1,0,0);
 CREATE TABLE IF NOT EXISTS _nb_instance_raft_receipts(slot INTEGER PRIMARY KEY,position INTEGER NOT NULL) STRICT;`)
	if err != nil {
		return fail(err)
	}
	// State left by an earlier pairing must never vote in a new one.
	if _, err = conn.ExecContext(ctx, `INSERT OR IGNORE INTO _nb_instance_raft_meta(key,raw) VALUES('binding',?)`, []byte(binding)); err != nil {
		return fail(err)
	}
	var bound []byte
	if err = conn.QueryRowContext(ctx, `SELECT raw FROM _nb_instance_raft_meta WHERE key='binding'`).Scan(&bound); err != nil {
		return fail(err)
	}
	if string(bound) != binding {
		return fail(errors.New(FileName + " belongs to a different pairing; move it aside before starting the new one"))
	}
	s := &diskStore{ctx: ctx, app: app, pool: pool, db: conn, initial: initial}
	if err = s.seedMembers(); err != nil {
		s.close()
		return nil, err
	}
	s.snapshot = &pb.Snapshot{Metadata: &pb.SnapshotMetadata{Index: proto.Uint64(1), Term: proto.Uint64(1), ConfState: &pb.ConfState{Voters: members}}}
	var raw []byte
	if err = conn.QueryRowContext(ctx, `SELECT raw FROM _nb_instance_raft_meta WHERE key='snapshot'`).Scan(&raw); err == nil {
		if err = proto.Unmarshal(raw, s.snapshot); err != nil {
			s.close()
			return nil, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *diskStore) close() {
	_ = s.db.Close()
	_ = s.pool.Close()
}

func (s *diskStore) InitialState() (*pb.HardState, *pb.ConfState, error) {
	var raw []byte
	err := s.db.QueryRowContext(s.ctx, `SELECT raw FROM _nb_instance_raft_meta WHERE key='hard'`).Scan(&raw)
	conf, confErr := s.confAt(s.ctx, s.db, 1<<63-1)
	if confErr != nil {
		return nil, nil, confErr
	}
	if errors.Is(err, sql.ErrNoRows) {
		return &pb.HardState{Term: proto.Uint64(1), Commit: proto.Uint64(1)}, conf, nil
	}
	if err != nil {
		return nil, nil, err
	}
	state := &pb.HardState{}
	err = proto.Unmarshal(raw, state)
	return state, conf, err
}
func (s *diskStore) Entries(lo, hi, maxSize uint64) ([]*pb.Entry, error) {
	if lo <= s.snapshot.GetMetadata().GetIndex() {
		return nil, raft.ErrCompacted
	}
	rows, err := s.db.QueryContext(s.ctx, `SELECT i,raw FROM _nb_instance_raft_log WHERE i>=? AND i<? ORDER BY i`, lo, hi)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*pb.Entry
	var bytes uint64
	for rows.Next() {
		var i uint64
		var raw []byte
		if err = rows.Scan(&i, &raw); err != nil {
			return nil, err
		}
		if i != lo+uint64(len(out)) {
			return nil, raft.ErrUnavailable
		}
		size := uint64(len(raw))
		if len(out) > 0 && (bytes > maxSize || size > maxSize-bytes) {
			return out, nil
		}
		e := &pb.Entry{}
		if err = proto.Unmarshal(raw, e); err != nil {
			return nil, err
		}
		out = append(out, e)
		bytes += size
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if lo+uint64(len(out)) != hi {
		return nil, raft.ErrUnavailable
	}
	return out, nil
}
func (s *diskStore) Term(i uint64) (uint64, error) {
	m := s.snapshot.GetMetadata()
	if i < m.GetIndex() {
		return 0, raft.ErrCompacted
	}
	if i == m.GetIndex() {
		return m.GetTerm(), nil
	}
	var term uint64
	err := s.db.QueryRowContext(s.ctx, `SELECT t FROM _nb_instance_raft_log WHERE i=?`, i).Scan(&term)
	if errors.Is(err, sql.ErrNoRows) {
		err = raft.ErrUnavailable
	}
	return term, err
}
func (s *diskStore) LastIndex() (uint64, error) {
	var index uint64
	err := s.db.QueryRowContext(s.ctx, `SELECT max(?,coalesce(max(i),0)) FROM _nb_instance_raft_log`, s.snapshot.GetMetadata().GetIndex()).Scan(&index)
	return index, err
}
func (s *diskStore) FirstIndex() (uint64, error)     { return s.snapshot.GetMetadata().GetIndex() + 1, nil }
func (s *diskStore) Snapshot() (*pb.Snapshot, error) { return s.snapshot, nil }

// saveReady commits the uncancelled suffix and new hard state together,
// before the caller enqueues any outbound Raft messages.
func (s *diskStore) saveReady(r raft.Ready) error {
	snap := !raft.IsEmptySnap(r.Snapshot)
	if len(r.Entries) == 0 && raft.IsEmptyHardState(r.HardState) && !snap {
		return nil
	}
	tx, err := s.db.BeginTx(s.ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockForWrite(tx); err != nil {
		return err
	}
	if snap {
		if err = s.installSnapshot(tx, r.Snapshot); err != nil {
			return err
		}
	}
	if len(r.Entries) > 0 {
		if _, err = tx.Exec(`DELETE FROM _nb_instance_raft_log WHERE i>=?`, r.Entries[0].GetIndex()); err != nil {
			return err
		}
		stmt, e := tx.Prepare(`INSERT INTO _nb_instance_raft_log(i,t,raw) VALUES(?,?,?)`)
		if e != nil {
			return e
		}
		defer stmt.Close()
		for _, e := range r.Entries {
			raw, err := proto.Marshal(e)
			if err != nil {
				return err
			}
			if _, err = stmt.Exec(e.GetIndex(), e.GetTerm(), raw); err != nil {
				return err
			}
		}
	}
	if !raft.IsEmptyHardState(r.HardState) {
		raw, err := proto.Marshal(r.HardState)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO _nb_instance_raft_meta(key,raw) VALUES('hard',?) ON CONFLICT(key) DO UPDATE SET raw=excluded.raw`, raw); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if snap {
		s.snapshot = r.Snapshot
	}
	return nil
}
func (s *diskStore) appliedIndex() (uint64, error) {
	var i uint64
	err := s.db.QueryRowContext(s.ctx, `SELECT i FROM _nb_instance_raft_applied WHERE singleton=1`).Scan(&i)
	return i, err
}
func (s *diskStore) apply(entries []*pb.Entry, changes map[uint64]*pb.ConfState) error {
	if len(entries) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(s.ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockForWrite(tx); err != nil {
		return err
	}
	var cursor uint64
	if err = tx.QueryRow(`SELECT i FROM _nb_instance_raft_applied WHERE singleton=1`).Scan(&cursor); err != nil {
		return err
	}
	for _, e := range entries {
		if e.GetIndex() <= cursor {
			continue // a retried commit that had already landed
		}
		if e.GetIndex() != cursor+1 {
			return fmt.Errorf("apply cursor gap: %d to %d", cursor, e.GetIndex())
		}
		if conf := changes[e.GetIndex()]; conf != nil {
			raw, err := proto.Marshal(conf)
			if err != nil {
				return err
			}
			if _, err = tx.Exec(`INSERT INTO _nb_instance_raft_conf(i,raw) VALUES (?,?)`, e.GetIndex(), raw); err != nil {
				return err
			}
		} else if e.GetType() != pb.EntryNormal {
			return errors.New("unhandled consensus configuration change")
		} else if raw := e.GetData(); len(raw) > 0 {
			var c relayCommand
			if err = json.Unmarshal(raw, &c); err != nil {
				return err
			}
			if err = applyRelay(tx, e.GetIndex(), c); err != nil {
				return err
			}
		}
		cursor = e.GetIndex()
	}
	if _, err = tx.Exec(`UPDATE _nb_instance_raft_applied SET i=? WHERE singleton=1`, cursor); err != nil {
		return err
	}
	snap, err := s.compact(tx)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if snap != nil {
		s.snapshot = snap
	}
	return nil
}

// lockForWrite must be the first statement of a transaction that will write.
// A deferred SQLite transaction that reads first cannot wait out a concurrent
// app write when it later upgrades; it fails at once with SQLITE_BUSY.
func lockForWrite(tx *sql.Tx) error {
	_, err := tx.Exec(`UPDATE _nb_instance_raft_applied SET i=i WHERE singleton=1`)
	return err
}

// seedMembers records the configured members once. Later changes come only
// from the replicated log, so a restart never restores a removed member.
func (s *diskStore) seedMembers() error {
	tx, err := s.db.BeginTx(s.ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT OR IGNORE INTO _nb_instance_raft_meta(key,raw) VALUES('seeded',x'01')`)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	for slot, m := range s.initial {
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO _nb_instance_raft_members(slot,node,epoch) VALUES(?,?,?)`, []any{slot, m.Node, m.Epoch}},
			{`INSERT INTO _nb_instance_raft_epochs(epoch) VALUES(?)`, []any{m.Epoch}},
			{`INSERT INTO _nb_instance_raft_receipts(slot,position) VALUES(?,0)`, []any{slot}},
		} {
			if _, err := tx.Exec(q.sql, q.args...); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
