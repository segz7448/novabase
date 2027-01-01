package pair

import (
	"errors"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/instancesync/internal/causal"
	"github.com/segz7448/novabase/plugins/instancesync/internal/inbox"
)

// Voters is the number of fixed first slots of an elected group.
const Voters = 3

// An elected group's members change while it runs, so each copy keeps the
// roster in its own database, updated in feed order. A removed member's row
// stays: change rows it produced may still be waiting to be staged and must be
// recognised as remote.
const rosterTable = `CREATE TABLE IF NOT EXISTS _nb_instance_members(node TEXT PRIMARY KEY,slot INTEGER NOT NULL,epoch TEXT NOT NULL,active INTEGER NOT NULL) STRICT`

// later reports whether this copy joins a group that already started, rather
// than being one of its configured starting members.
func (p Pair) later() bool {
	return int(p.Slot) >= len(p.Members) || p.Members[p.Slot] != (Member{Node: p.LocalID, Epoch: p.Epoch})
}

func (p Pair) seedRoster(app core.App) error {
	if _, err := app.DB().NewQuery(rosterTable).Execute(); err != nil {
		return err
	}
	for slot, m := range p.Members {
		// A later member's own row, and any earlier occupant of its slot or
		// name, come from the group snapshot.
		if p.later() && (slot == int(p.Slot) || m.Node == p.LocalID) {
			continue
		}
		if _, err := app.DB().NewQuery(`INSERT INTO _nb_instance_members(node,slot,epoch,active) VALUES({:n},{:s},{:e},1)`).
			Bind(dbx.Params{"n": m.Node, "s": slot, "e": m.Epoch}).Execute(); err != nil {
			return err
		}
	}
	return nil
}

// Current returns p with the membership this copy has applied so far. Pairs
// and fixed hubs are returned unchanged.
func (p Pair) Current(app core.App) (Pair, error) {
	if !p.Failover {
		return p, nil
	}
	var rows []struct {
		Node   string `db:"node"`
		Slot   uint8  `db:"slot"`
		Epoch  string `db:"epoch"`
		Active bool   `db:"active"`
	}
	if err := app.ConcurrentDB().NewQuery(`SELECT node,slot,epoch,active FROM _nb_instance_members`).All(&rows); err != nil {
		return p, err
	}
	members := make([]Member, causal.MaxReplicas)
	former := map[string]bool{}
	for _, r := range rows {
		if !r.Active {
			former[r.Node] = true
		} else if int(r.Slot) < len(members) {
			members[r.Slot] = Member{Node: r.Node, Epoch: r.Epoch}
		}
	}
	p.Members, p.former = members, former
	return p, nil
}

// applyMember records one membership change at its place in the feed.
func (p Pair) applyMember(tx core.App, c MemberChange) error {
	if c.Slot < Voters || c.Slot >= causal.MaxReplicas {
		return errors.New("invalid membership change in the feed")
	}
	if c.Remove {
		_, err := tx.DB().NewQuery(`UPDATE _nb_instance_members SET active=0 WHERE slot={:s} AND active=1`).Bind(dbx.Params{"s": c.Slot}).Execute()
		return err
	}
	args := dbx.Params{"n": c.Node, "s": c.Slot, "e": c.Epoch}
	if _, err := tx.DB().NewQuery(`INSERT INTO _nb_instance_members(node,slot,epoch,active) VALUES({:n},{:s},{:e},1)
		ON CONFLICT(node) DO UPDATE SET slot=excluded.slot,epoch=excluded.epoch,active=1`).Bind(args).Execute(); err != nil {
		return err
	}
	if c.Node == p.LocalID {
		return nil
	}
	// A returning node starts a new window sequence under its new epoch.
	if _, err := tx.DB().NewQuery(`DELETE FROM _nb_instance_inbox WHERE sender={:n}`).Bind(args).Execute(); err != nil {
		return err
	}
	return inbox.Enroll(tx, c.Node, c.Epoch, 0)
}
