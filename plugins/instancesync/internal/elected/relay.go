package elected

import (
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/segz7448/novabase/plugins/instancesync/internal/causal"
	"github.com/segz7448/novabase/plugins/instancesync/internal/pair"
)

type relayCommand struct {
	Slot    uint8              `json:"slot"`
	After   int64              `json:"after,omitempty"`
	Head    int64              `json:"head,omitempty"`
	Window  json.RawMessage    `json:"window,omitempty"`
	Receipt int64              `json:"receipt,omitempty"`
	Sender  string             `json:"sender,omitempty"`
	Epoch   string             `json:"epoch,omitempty"`
	Member  *pair.MemberChange `json:"member,omitempty"`
}

// applyRelay applies a committed command. Only a contiguous source prefix is
// acknowledged; retries after a leader change do not fan out another copy.
func applyRelay(tx *sql.Tx, index uint64, c relayCommand) error {
	if c.Slot >= causal.MaxReplicas {
		return errors.New("unknown committed writer slot")
	}
	if c.Member != nil {
		return applyChange(tx, index, *c.Member)
	}
	if c.Receipt > 0 {
		_, err := tx.Exec(`UPDATE _nb_instance_raft_receipts SET position=? WHERE slot=? AND position<? AND ?<=(SELECT head FROM _nb_instance_raft_progress WHERE id=1)`, c.Receipt, c.Slot, c.Receipt, c.Receipt)
		return err
	}
	if c.After < 0 || c.Head <= c.After || c.Head-c.After != 1 || len(c.Window) == 0 || !json.Valid(c.Window) {
		return errors.New("invalid committed writer command")
	}
	// A window proposed before its writer was removed is dropped by every voter.
	var member int
	if err := tx.QueryRow(`SELECT count(*) FROM _nb_instance_raft_members WHERE slot=? AND node=? AND epoch=?`, c.Slot, c.Sender, c.Epoch).Scan(&member); err != nil {
		return err
	}
	if member != 1 {
		return nil
	}
	var head int64
	if err := tx.QueryRow(`SELECT coalesce((SELECT head FROM _nb_instance_raft_sources WHERE slot=?),0)`, c.Slot).Scan(&head); err != nil {
		return err
	}
	if c.Head <= head || c.After != head {
		return nil
	}
	if _, err := tx.Exec(`UPDATE _nb_instance_raft_progress SET head=head+1 WHERE id=1`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO _nb_instance_raft_feed(position,idx,slot,head,member,window) SELECT head,?,?,?,0,? FROM _nb_instance_raft_progress WHERE id=1`, index, c.Slot, c.Head, []byte(c.Window)); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO _nb_instance_raft_sources(slot,head) VALUES(?,?) ON CONFLICT(slot) DO UPDATE SET head=excluded.head`, c.Slot, c.Head); err != nil {
		return err
	}
	return nil
}

// Frame carries a dense relay position independent of the Raft term or index.
type Frame struct {
	Position int64              `json:"position"`
	Window   pair.Window        `json:"window"`
	Member   *pair.MemberChange `json:"member,omitempty"`
}
