package pair

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/cdc"
	"github.com/segz7448/novabase/plugins/instancesync/internal/records"
)

// A group snapshot carries only what the feed already shares: the causal state
// of synced rows, their files, and the cursors needed to continue from one
// feed position. No accounts, settings or other collections leave the source.

type transferLine struct {
	Head   *transferHead   `json:"head,omitempty"`
	Record *records.Record `json:"record,omitempty"`
	Files  []Attachment    `json:"files,omitempty"`
	// End is the record count; a snapshot without it was cut short.
	End *int `json:"end,omitempty"`
}

type transferHead struct {
	Contract string           `json:"contract"`
	Source   string           `json:"source"`
	Position int64            `json:"position"`
	Receipts []transferInbox  `json:"receipts"`
	Members  []transferMember `json:"members"`
}

type transferInbox struct {
	Sender string `json:"sender" db:"sender"`
	Epoch  string `json:"epoch" db:"epoch"`
	Head   int64  `json:"head" db:"head"`
}

type transferMember struct {
	Node   string `json:"node" db:"node"`
	Slot   uint8  `json:"slot" db:"slot"`
	Epoch  string `json:"epoch" db:"epoch"`
	Active bool   `json:"active" db:"active"`
}

// ErrNotYetMember means the source has not applied the asker's addition, so a
// snapshot from it could miss edits made under the slot's earlier occupant.
var ErrNotYetMember = errors.New("the source has not applied that member's addition")

// Export writes a snapshot for the active member node, consistent at one feed
// position, from a single read transaction.
func (p Pair) Export(ctx context.Context, app core.App, node, epoch string, out io.Writer) error {
	db, ok := app.ConcurrentDB().(*dbx.DB)
	if !ok || !p.Failover {
		return errors.New("snapshots require an elected group and the app read pool")
	}
	return db.TransactionalContext(ctx, &sql.TxOptions{ReadOnly: true}, func(tx *dbx.Tx) error {
		head := transferHead{Contract: p.contractID(), Source: p.LocalID}
		if err := tx.NewQuery(`SELECT node,slot,epoch,active FROM _nb_instance_members`).All(&head.Members); err != nil {
			return err
		}
		joined := false
		for _, m := range head.Members {
			joined = joined || m.Active && m.Node == node && m.Epoch == epoch
		}
		if !joined {
			return ErrNotYetMember
		}
		var sent int64
		if err := tx.NewQuery(`SELECT (SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-failover-feed'),
			(SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-failover-sent')`).Row(&head.Position, &sent); err != nil {
			return err
		}
		if err := tx.NewQuery(`SELECT sender,epoch,head FROM _nb_instance_inbox`).All(&head.Receipts); err != nil {
			return err
		}
		head.Receipts = append(head.Receipts, transferInbox{p.LocalID, p.Epoch, sent})
		enc := json.NewEncoder(out)
		if err := enc.Encode(transferLine{Head: &head}); err != nil {
			return err
		}
		rows, err := tx.NewQuery(`SELECT state FROM _nb_instance_versions ORDER BY collection,id`).WithContext(ctx).Rows()
		if err != nil {
			return err
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var r records.Record
			if err := json.Unmarshal([]byte(raw), &r); err != nil {
				return err
			}
			if _, synced := p.Scope[r.Collection]; !synced {
				continue
			}
			files, err := p.liveFiles(app, tx, r)
			if err != nil {
				return err
			}
			if err := enc.Encode(transferLine{Record: &r, Files: files}); err != nil {
				return err
			}
			count++
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		return enc.Encode(transferLine{End: &count})
	})
}

func (p Pair) liveFiles(app core.App, tx *dbx.Tx, r records.Record) ([]Attachment, error) {
	keys, err := p.activeFiles(app, []records.Record{r})
	if err != nil {
		return nil, err
	}
	var out []Attachment
	for key := range keys {
		a := Attachment{Collection: key.collection, Record: key.record, Name: key.name}
		if err := tx.NewQuery(`SELECT digest,data FROM _nb_instance_files WHERE collection={:c} AND record={:r} AND name={:n}`).
			Bind(dbx.Params{"c": key.collection, "r": key.record, "n": key.name}).Row(&a.Digest, &a.Bytes); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// Joining reports whether this copy was enrolled as a later member and has not
// imported a group snapshot yet. It must not take writes until it has.
func Joining(app core.App) (bool, error) {
	var pending int
	err := app.ConcurrentDB().NewQuery(`SELECT coalesce((SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-failover-joining'),0)`).Row(&pending)
	return pending == 1, err
}

// Import merges a snapshot into an untouched baseline copy in one transaction,
// then leaves the copy ready to follow the feed from the snapshot's position.
func (p Pair) Import(ctx context.Context, app core.App, in io.Reader) error {
	dec := json.NewDecoder(in)
	dec.DisallowUnknownFields()
	return app.RunInTransaction(func(tx core.App) error {
		pending, err := Joining(tx)
		if err != nil {
			return err
		}
		if !pending {
			return errors.New("this copy is not waiting for a group snapshot")
		}
		// Anything this copy changed itself would be discarded or would reuse a
		// causal counter, so it must have nothing to send.
		if err := p.Stage(tx); err != nil {
			return err
		}
		var queued int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_instance_outbox`).Row(&queued); err != nil {
			return err
		}
		if queued != 0 {
			return errors.New("this copy has local edits; start again from an untouched baseline")
		}
		var first transferLine
		if err := dec.Decode(&first); err != nil || first.Head == nil {
			return errors.New("invalid group snapshot")
		}
		head := *first.Head
		if head.Contract != p.contractID() {
			return errors.New("snapshot belongs to a different group")
		}
		// Replace the roster first: it decides which slots and origins are valid.
		if _, err := tx.DB().NewQuery(`DELETE FROM _nb_instance_members`).Execute(); err != nil {
			return err
		}
		joined := false
		for _, m := range head.Members {
			if _, err := tx.DB().NewQuery(`INSERT INTO _nb_instance_members(node,slot,epoch,active) VALUES({:n},{:s},{:e},{:a})`).
				Bind(dbx.Params{"n": m.Node, "s": m.Slot, "e": m.Epoch, "a": m.Active}).Execute(); err != nil {
				return err
			}
			joined = joined || m.Active && m.Node == p.LocalID && m.Epoch == p.Epoch && m.Slot == p.Slot
		}
		if !joined {
			return ErrNotYetMember
		}
		cur, err := p.Current(tx)
		if err != nil {
			return err
		}
		count := 0
		for {
			var line transferLine
			if err := dec.Decode(&line); err != nil {
				return errors.New("group snapshot was cut short")
			}
			if line.End != nil {
				if *line.End != count {
					return errors.New("group snapshot is incomplete")
				}
				break
			}
			if line.Record == nil {
				return errors.New("invalid group snapshot")
			}
			if err := cur.importRecord(ctx, tx, head.Source, *line.Record, line.Files); err != nil {
				return err
			}
			count++
		}
		if _, err := tx.DB().NewQuery(`DELETE FROM _nb_instance_inbox`).Execute(); err != nil {
			return err
		}
		for _, r := range head.Receipts {
			if r.Sender == p.LocalID {
				continue
			}
			if _, err := tx.DB().NewQuery(`INSERT INTO _nb_instance_inbox(sender,epoch,head) VALUES({:s},{:e},{:h})`).
				Bind(dbx.Params{"s": r.Sender, "e": r.Epoch, "h": r.Head}).Execute(); err != nil {
				return err
			}
		}
		_, err = tx.DB().NewQuery(`UPDATE _nb_cdc_state SET value=CASE key WHEN 'instance-failover-joining' THEN 0 ELSE {:p} END
			WHERE key IN('instance-failover-joining','instance-failover-feed','instance-failover-durable')`).Bind(dbx.Params{"p": head.Position}).Execute()
		return err
	})
}

func (p Pair) importRecord(ctx context.Context, tx core.App, source string, r records.Record, files []Attachment) error {
	s, ok := p.Scope[r.Collection]
	if !ok || s.Schema != r.Schema {
		return errors.New("snapshot row outside the agreed scope")
	}
	check := Window{Records: []records.Record{r}}
	if err := p.validateRecords(check); err != nil {
		return err
	}
	if err := r.Validate(); err != nil {
		return err
	}
	for _, a := range files {
		if a.Collection != r.Collection || a.Record != r.ID {
			return errors.New("snapshot file does not belong to its row")
		}
		if err := storeFile(tx, a); err != nil {
			return err
		}
	}
	return cdc.WithOrigin(tx, source, func(marked core.App) error {
		merged, err := records.Merge(marked, r)
		if err != nil {
			return err
		}
		if err := p.Project(ctx, marked, merged); err != nil {
			return err
		}
		return p.pruneAttachments(marked, []records.Record{merged})
	})
}
