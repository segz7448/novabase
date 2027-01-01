package elected

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/plugins/instancesync/internal/causal"
	"github.com/segz7448/novabase/plugins/instancesync/internal/pair"
)

const fixedSlots = 3 // the voters

var memberName = regexp.MustCompile(`^[a-zA-Z0-9_-]{16,100}$`)

// ErrMembership means a request does not fit the group's current members.
var ErrMembership = errors.New("request does not match the current members")

// dbError separates a failed read, which must be retried, from a refusal.
type dbError struct{ error }

type queryRower interface {
	QueryRow(query string, args ...any) *sql.Row
}

// checkChange is evaluated identically by the leader before proposing and by
// every voter when applying, so a racing or stale change is a no-op everywhere.
func checkChange(tx queryRower, c pair.MemberChange) error {
	if c.Slot < fixedSlots || c.Slot >= causal.MaxReplicas {
		return errors.New("only slots after the three voters can change")
	}
	var active int
	if err := tx.QueryRow(`SELECT count(*) FROM _nb_instance_raft_members WHERE slot=?`, c.Slot).Scan(&active); err != nil {
		return &dbError{err}
	}
	if c.Remove {
		if active == 0 {
			return errors.New("that slot has no member")
		}
		return nil
	}
	if !memberName.MatchString(c.Node) || !memberName.MatchString(c.Epoch) {
		return errors.New("invalid member name or epoch")
	}
	var used int
	if err := tx.QueryRow(`SELECT (SELECT count(*) FROM _nb_instance_raft_members WHERE node=?)
		+(SELECT count(*) FROM _nb_instance_raft_epochs WHERE epoch=?)`, c.Node, c.Epoch).Scan(&used); err != nil {
		return &dbError{err}
	}
	if active != 0 || used != 0 {
		return errors.New("slot or name is taken, or the epoch was used before")
	}
	return nil
}

func applyChange(tx *sql.Tx, index uint64, c pair.MemberChange) error {
	if err := checkChange(tx, c); err != nil {
		var broken *dbError
		if errors.As(err, &broken) {
			return err
		}
		return nil
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE _nb_instance_raft_progress SET head=head+1 WHERE id=1`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO _nb_instance_raft_feed(position,idx,slot,head,member,window) SELECT head,?,?,0,1,? FROM _nb_instance_raft_progress WHERE id=1`, index, c.Slot, raw); err != nil {
		return err
	}
	// Either way the slot's writer sequence starts over.
	if _, err := tx.Exec(`DELETE FROM _nb_instance_raft_sources WHERE slot=?`, c.Slot); err != nil {
		return err
	}
	if c.Remove {
		if _, err := tx.Exec(`DELETE FROM _nb_instance_raft_members WHERE slot=?`, c.Slot); err != nil {
			return err
		}
		// Its missing confirmation no longer holds back cleanup.
		_, err := tx.Exec(`DELETE FROM _nb_instance_raft_receipts WHERE slot=?`, c.Slot)
		return err
	}
	if _, err := tx.Exec(`INSERT INTO _nb_instance_raft_members(slot,node,epoch) VALUES(?,?,?)`, c.Slot, c.Node, c.Epoch); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO _nb_instance_raft_epochs(epoch) VALUES(?)`, c.Epoch); err != nil {
		return err
	}
	// Keep everything after the join point until the new copy confirms it.
	_, err = tx.Exec(`INSERT INTO _nb_instance_raft_receipts(slot,position) SELECT ?,head FROM _nb_instance_raft_progress WHERE id=1`, c.Slot)
	return err
}

// Members returns the members this voter has applied, indexed by slot.
func (n *Node) Members() ([causal.MaxReplicas]pair.Member, error) {
	var out [causal.MaxReplicas]pair.Member
	var rows []struct {
		Slot  uint8  `db:"slot"`
		Node  string `db:"node"`
		Epoch string `db:"epoch"`
	}
	if err := n.store.pool.NewQuery(`SELECT slot,node,epoch FROM _nb_instance_raft_members`).All(&rows); err != nil {
		return out, err
	}
	for _, r := range rows {
		out[r.Slot] = pair.Member{Node: r.Node, Epoch: r.Epoch}
	}
	return out, nil
}

func (n *Node) isMember(slot uint8, node, epoch string) (bool, error) {
	var count int
	err := n.store.pool.NewQuery(`SELECT count(*) FROM _nb_instance_raft_members WHERE slot={:s} AND node={:n} AND epoch={:e}`).
		Bind(dbx.Params{"s": slot, "n": node, "e": epoch}).Row(&count)
	return count == 1, err
}

// Change adds or removes a member and returns the feed position of that change.
func (n *Node) Change(ctx context.Context, c pair.MemberChange) (int64, error) {
	if n.Leader() != n.id {
		return 0, ErrNotLeader
	}
	if c.Remove {
		c.Node, c.Epoch = "", ""
	}
	tx, err := n.store.pool.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, err
	}
	err = checkChange(tx, c)
	_ = tx.Rollback()
	if err != nil {
		return 0, errors.Join(ErrMembership, err)
	}
	var before int64
	if err = n.store.pool.NewQuery(`SELECT head FROM _nb_instance_raft_progress WHERE id=1`).Row(&before); err != nil {
		return 0, err
	}
	data, err := json.Marshal(relayCommand{Slot: c.Slot, Member: &c})
	if err != nil {
		return 0, err
	}
	if err = n.propose(ctx, data); err != nil {
		return 0, err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return 0, err
	}
	var position int64
	err = n.wait(ctx, func() (bool, error) {
		err := n.store.pool.NewQuery(`SELECT coalesce(max(position),0) FROM _nb_instance_raft_feed WHERE member=1 AND position>{:p} AND window={:w}`).
			Bind(dbx.Params{"p": before, "w": raw}).Row(&position)
		return position > 0, err
	})
	return position, err
}
