// Package pair ties a local CDC reader, causal records and durable receipts
// together. It does not open network routes. Setup must supply a verified
// baseline, authenticated peer identities, and the permitted schema projection.
package pair

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/cdc"
	"github.com/segz7448/novabase/plugins/instancesync/internal/inbox"
	"github.com/segz7448/novabase/plugins/instancesync/internal/records"
)

const (
	resolutionOrigin = "__nb_instance_resolution"
	consumer         = "turbo-x100.instance-sync"
	maxRows          = 10000
	maxBody          = 16 << 20
)

type Projection struct {
	Schema string
	Fields map[string]bool
	Kinds  map[string]string `json:",omitempty"` // conflict-free fields
}

// Member binds a fixed slot to its durable node identity and incarnation.
type Member struct {
	Node  string `json:"node"`
	Epoch string `json:"epoch"`
}

type Pair struct {
	LocalID        string
	Epoch          string
	Slot           uint8
	RemoteID       string
	RemoteEpoch    string
	Scope          map[string]Projection // verified stable collection IDs
	BaselineDigest string
	Members        []Member        `json:",omitempty"` // slot 0 is the hub; absent for v1 pairs
	Failover       bool            `json:",omitempty"`
	former         map[string]bool // removed members of an elected group
}

type Window struct {
	Sender      string           `json:"sender"`
	Epoch       string           `json:"epoch"`
	Slot        uint8            `json:"slot"`
	Contract    string           `json:"contract"`
	After       int64            `json:"after"`
	Head        int64            `json:"head"`
	Records     []records.Record `json:"records"`
	Attachments []Attachment     `json:"attachments,omitempty"`
}

func Install(app core.App) error {
	if err := inbox.Install(app); err != nil {
		return err
	}
	if err := records.Install(app); err != nil {
		return err
	}
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS _nb_instance_outbox (head INTEGER PRIMARY KEY, window TEXT NOT NULL) STRICT`,
		`CREATE TABLE IF NOT EXISTS _nb_instance_files (collection TEXT NOT NULL, record TEXT NOT NULL, name TEXT NOT NULL, digest TEXT NOT NULL, data BLOB NOT NULL, PRIMARY KEY(collection,record,name)) WITHOUT ROWID, STRICT`,
		`CREATE TABLE IF NOT EXISTS _nb_instance_scope (collection TEXT NOT NULL, field TEXT NOT NULL, PRIMARY KEY(collection,field)) WITHOUT ROWID, STRICT`,
	} {
		if _, err := app.DB().NewQuery(ddl).Execute(); err != nil {
			return err
		}
	}
	return nil
}

// Enroll must only be called after the remote replica and baseline are
// validated by the authorized transport/baseline setup.
func (p Pair) Enroll(app core.App, remoteHead int64) error {
	if len(p.Scope) == 0 {
		return errors.New("empty instance scope")
	}
	if len(p.Members) == 0 {
		if p.LocalID == p.RemoteID || p.Slot > 1 {
			return errors.New("invalid replica pairing")
		}
		return inbox.Enroll(app, p.RemoteID, p.RemoteEpoch, remoteHead)
	}
	if !p.Failover && int(p.Slot) >= len(p.Members) {
		return errors.New("local slot not enrolled")
	}
	if p.Failover {
		if err := p.seedRoster(app); err != nil {
			return err
		}
		if p.later() {
			if _, err := app.DB().NewQuery(`INSERT INTO _nb_cdc_state(key,value) VALUES ('instance-failover-joining',1)`).Execute(); err != nil {
				return err
			}
		}
		if _, err := app.DB().NewQuery(`INSERT INTO _nb_cdc_state(key,value) VALUES ('instance-failover-feed',0),('instance-failover-durable',0),('instance-failover-sent',0)`).Execute(); err != nil {
			return err
		}
	}
	if p.Slot == 0 && !p.Failover {
		if _, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_instance_delivery (slot INTEGER PRIMARY KEY,head INTEGER NOT NULL CHECK(head>=0)) STRICT`).Execute(); err != nil {
			return err
		}
	}
	for i, m := range p.Members {
		if i == int(p.Slot) || m.Node == p.LocalID || !p.Failover && p.Slot != 0 && i != 0 {
			continue
		}
		if err := inbox.Enroll(app, m.Node, m.Epoch, remoteHead); err != nil {
			return err
		}
		if p.Slot == 0 && !p.Failover {
			if _, err := app.DB().NewQuery(`INSERT INTO _nb_instance_delivery(slot,head) VALUES ({:s},0)`).Bind(dbx.Params{"s": i}).Execute(); err != nil {
				return err
			}
		}
	}
	return nil
}

// StagePending skips the writer pool on an idle poll. Received windows use
// Stage directly inside the apply transaction before touching peer data.
func (p Pair) StagePending(app core.App) error {
	caughtUp, err := cdc.ConsumerCaughtUp(app, consumer)
	if err != nil || caughtUp {
		return err
	}
	return p.Stage(app)
}

// StageUnderPressure stages early once unstaged changes reach a quarter of the
// window limits. Delivery retries back off to a minute while a peer is away, and
// a backlog past the limits can never be staged, so waiting for the next retry
// could stall the pair for good. Below the threshold it writes nothing.
func (p Pair) StageUnderPressure(app core.App) error {
	rows, size, err := cdc.ConsumerBacklog(app, consumer)
	if err != nil || rows < maxRows/4 && size < maxBody/4 {
		return err
	}
	return p.Stage(app)
}

// Stage atomically saves one outgoing CDC window. There can be more than one
// safely committed source transaction in a window; none are split.
func (p Pair) Stage(app core.App) error {
	return cdc.ConsumeWindow(app, consumer, maxRows, maxBody, func(tx core.App, after, head int64, changes []cdc.Change) error {
		p, err := p.Current(tx)
		if err != nil {
			return err
		}
		if len(changes) != 0 {
			if _, err := p.snapshotScope(tx); err != nil {
				return err
			}
		}
		// Save just the final causal state for each touched row. This still retains
		// same-field concurrency and the chosen window's entire net change.
		type row struct{ collection, id string }
		byKey := map[row]records.Record{}
		for _, ch := range changes {
			_, selected := p.Scope[ch.CollectionID]
			if !selected || p.remoteOrigin(ch.Origin) || ch.Origin == resolutionOrigin {
				continue
			}
			if ch.Origin != "" {
				return errors.New("unknown CDC source identity")
			}
			projection := p.Scope[ch.CollectionID]
			if ch.Schema != projection.Schema {
				return fmt.Errorf("source schema changed for collection %s", ch.CollectionID)
			}
			values := map[string]json.RawMessage{}
			if ch.Data != "" {
				if err := json.Unmarshal([]byte(ch.Data), &values); err != nil {
					return err
				}
				for k := range values {
					if !projection.Fields[k] {
						delete(values, k)
					}
				}
			}
			if ch.Op == "update" && len(values) == 0 {
				continue
			}
			rec, err := records.Capture(tx, p.Slot, records.Local{Collection: ch.CollectionID, ID: ch.RecordID, Schema: ch.Schema, Operation: ch.Op, Values: values, Kinds: projection.Kinds})
			if err != nil {
				return err
			}
			byKey[row{ch.CollectionID, ch.RecordID}] = rec
		}
		// Suppress echo-only windows if no outbound work is pending. Keep the
		// source CDC cursor moving, but use a separate durable egress cursor so this
		// does not create an apparent gap for the peer.
		if len(byKey) == 0 {
			return nil
		}
		items := make([]records.Record, 0, len(byKey))
		for _, rec := range byKey {
			items = append(items, rec)
		}
		if err := p.enqueue(tx, items); err != nil {
			return err
		}
		return p.pruneAttachments(tx, items)
	})
}

// enqueue assigns a durable logical window number separate from the CDC
// sequence. Owner conflict resolutions can publish a window even when the
// chosen value was already on screen and caused no stored-column change.
func (p Pair) enqueue(tx core.App, items []records.Record) error {
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Collection != b.Collection {
			return a.Collection < b.Collection
		}
		return a.ID < b.ID
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	attachments, err := p.stageAttachments(ctx, tx, items, false)
	if err != nil {
		return err
	}
	return p.enqueueWindow(tx, Window{Records: items, Attachments: attachments})
}

// enqueueWindow commits one payload shared by every egress link. Reuse the
// accepted input for hub relay, preserving its exact causal history.
func (p Pair) enqueueWindow(tx core.App, w Window) error {
	var after int64
	if err := tx.DB().NewQuery(`SELECT COALESCE((SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-outbox-head'),0)`).Row(&after); err != nil {
		return err
	}
	if after == 9223372036854775807 {
		return errors.New("outbox sequence exhausted")
	}
	w.Sender, w.Epoch, w.Slot, w.Contract = p.LocalID, p.Epoch, p.Slot, p.contractID()
	w.After, w.Head = after, after+1
	payload, err := json.Marshal(w)
	if err != nil {
		return err
	}
	limit := maxBody
	if len(p.Members) > 0 && p.Slot != 0 {
		limit -= 256
	} // room for the hub envelope
	if len(payload) > limit {
		return errors.New("outgoing instance sync window exceeds the transport limit")
	}
	args := dbx.Params{"h": w.Head, "w": string(payload)}
	if _, err = tx.DB().NewQuery(`INSERT INTO _nb_instance_outbox (head,window) VALUES ({:h},{:w})`).Bind(args).Execute(); err != nil {
		return err
	}
	_, err = tx.DB().NewQuery(`INSERT INTO _nb_cdc_state (key,value) VALUES ('instance-outbox-head',{:h}) ON CONFLICT(key) DO UPDATE SET value=excluded.value`).Bind(args).Execute()
	return err
}

// Next returns the oldest unacknowledged window, or nil while idle.
func Next(app core.App) (*Window, error) {
	var data string
	err := app.ConcurrentDB().NewQuery(`SELECT window FROM _nb_instance_outbox ORDER BY head LIMIT 1`).Row(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var w Window
	if err := json.Unmarshal([]byte(data), &w); err != nil {
		return nil, err
	}
	return &w, nil
}

// Acknowledge is for an authenticated receipt for the oldest staged window.
func Acknowledge(app core.App, head int64) error {
	_, err := app.DB().NewQuery(`DELETE FROM _nb_instance_outbox WHERE head={:h} AND head=(SELECT MIN(head) FROM _nb_instance_outbox)`).Bind(dbx.Params{"h": head}).Execute()
	return err
}

// contractID is identical on both peers, despite their opposite replica slots.
// The authenticated request must commit to the same version, baseline and
// approved selection before it can advance any replication state.
func (p Pair) contractID() string {
	if len(p.Members) > 0 {
		protocol, members := "turbo-x100.instance.hub.v1", p.Members
		if p.Failover {
			protocol = "turbo-x100.instance.failover.v2"
			// Only the voters are fixed; the others may change while running.
			members = members[:Voters]
		}
		encoded, _ := json.Marshal(struct {
			Protocol, Baseline string
			Scope              map[string]Projection
			Members            []Member
		}{protocol, p.BaselineDigest, p.Scope, members})
		sum := sha256.Sum256(encoded)
		return hex.EncodeToString(sum[:])
	}
	encoded, _ := json.Marshal(struct {
		Protocol string
		Baseline string
		Scope    map[string]Projection
	}{"turbo-x100.instance.v1", p.BaselineDigest, p.Scope})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// ValidateWindow checks that a canonical payload matches this replication group.
func (p Pair) ValidateWindow(w Window) error {
	if !p.accepts(w) || w.Contract != p.contractID() || len(w.Records) == 0 || len(w.Records) > maxRows {
		return errors.New("invalid remote scope or incarnation")
	}
	return p.validateRecords(w)
}

func (p Pair) validateRecords(w Window) error {
	for i, r := range w.Records {
		if i > 0 {
			prev := w.Records[i-1]
			if r.Collection < prev.Collection || r.Collection == prev.Collection && r.ID <= prev.ID {
				return errors.New("noncanonical replication order or duplicate row")
			}
		}
		s, ok := p.Scope[r.Collection]
		if !ok || s.Schema != r.Schema {
			return errors.New("remote collection or schema not selected")
		}
		if r.ID == "" || !r.Within(max(2, len(p.Members))) {
			return errors.New("remote record has invalid identity or slots")
		}
		for field := range r.Fields {
			if !s.Fields[field] || s.Kinds[field] != "" {
				return errors.New("remote field not selected")
			}
		}
		for field := range r.Counters {
			if !s.Fields[field] || s.Kinds[field] != records.KindCounter {
				return errors.New("remote counter not selected")
			}
		}
		for field := range r.Sets {
			if !s.Fields[field] || s.Kinds[field] != records.KindSet {
				return errors.New("remote set not selected")
			}
		}
	}
	return nil
}

// Apply rechecks peer identity and scope, drains concurrent target mutations,
// merges the entire window and writes the receipt atomically. Projection must
// perform only SQLite operations through tx and must preserve approved scope.
func (p Pair) Apply(app core.App, w Window, project func(core.App, records.Record) error) (bool, error) {
	if project == nil {
		return false, errors.New("missing projection")
	}
	p, err := p.Current(app)
	if err != nil {
		return false, err
	}
	if err := p.ValidateWindow(w); err != nil {
		return false, err
	}
	return inbox.Apply(app, inbox.Window{Sender: w.Sender, Epoch: w.Epoch, After: w.After, Head: w.Head}, func(tx core.App) error {
		if _, err := p.snapshotScope(tx); err != nil {
			return err
		}
		if err := p.Stage(tx); err != nil {
			return err
		}
		if err := p.ingestAttachments(tx, w); err != nil {
			return err
		}
		if len(p.Members) > 0 && p.Slot == 0 && !p.Failover {
			if err := p.enqueueWindow(tx, w); err != nil {
				return err
			}
		}
		return cdc.WithOrigin(tx, w.Sender, func(marked core.App) error {
			merged := make([]records.Record, 0, len(w.Records))
			for _, incoming := range w.Records {
				r, err := records.Merge(marked, incoming)
				if err != nil {
					return err
				}
				if err := project(marked, r); err != nil {
					return err
				}
				merged = append(merged, r)
			}
			return p.pruneAttachments(marked, merged)
		})
	})
}

func (p Pair) accepts(w Window) bool {
	if len(p.Members) == 0 {
		return w.Sender == p.RemoteID && w.Epoch == p.RemoteEpoch && w.Slot == 1-p.Slot
	}
	if int(w.Slot) >= len(p.Members) || (!p.Failover && w.Slot == p.Slot) || (!p.Failover && p.Slot != 0 && w.Slot != 0) {
		return false
	}
	m := p.Members[w.Slot]
	if m.Node == "" {
		return false // an unused or vacated slot
	}
	return m.Node == w.Sender && m.Epoch == w.Epoch
}

func (p Pair) remoteOrigin(origin string) bool {
	if p.Failover && p.former[origin] {
		return true
	}
	if len(p.Members) == 0 {
		return origin == p.RemoteID
	}
	for i, m := range p.Members {
		if i != int(p.Slot) && p.accepts(Window{Slot: uint8(i), Sender: m.Node, Epoch: m.Epoch}) && origin == m.Node {
			return true
		}
	}
	return false
}

// NextFor reads a hub delivery without keeping a SQLite transaction open over
// the network. Slow or disconnected peers do not delay other peers.
func NextFor(app core.App, slot uint8) (*Window, error) {
	var raw string
	err := app.ConcurrentDB().NewQuery(`SELECT o.window FROM _nb_instance_delivery d JOIN _nb_instance_outbox o ON o.head=d.head+1 WHERE d.slot={:s}`).Bind(dbx.Params{"s": slot}).Row(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var w Window
	err = json.Unmarshal([]byte(raw), &w)
	return &w, err
}

// AcknowledgeFor advances only the selected peer and drops bytes only after
// every enrolled peer has confirmed the same contiguous prefix.
func AcknowledgeFor(app core.App, slot uint8, head int64) error {
	return app.RunInTransaction(func(tx core.App) error {
		res, err := tx.DB().NewQuery(`UPDATE _nb_instance_delivery SET head={:h} WHERE slot={:s} AND head={:h}-1 AND EXISTS(SELECT 1 FROM _nb_instance_outbox WHERE head={:h})`).Bind(dbx.Params{"s": slot, "h": head}).Execute()
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.New("hub receipt did not advance")
		}
		_, err = tx.DB().NewQuery(`DELETE FROM _nb_instance_outbox WHERE head<=(SELECT MIN(head) FROM _nb_instance_delivery)`).Execute()
		return err
	})
}

// FeedCursor is the durable applied position of the elected-hub stream. It
// advances atomically with the source receipt and data projection.
func FeedCursor(app core.App) (int64, error) {
	var head int64
	err := app.ConcurrentDB().NewQuery(`SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-failover-feed'`).Row(&head)
	return head, err
}

// ApplyFed advances one globally ordered feed position: either a writer's
// window or a membership change. A copy already owns its own edits, so their
// echoed window only advances the cursor.
func (p Pair) ApplyFed(ctx context.Context, app core.App, position int64, w Window, change *MemberChange) error {
	if !p.Failover || position < 1 {
		return errors.New("invalid elected-hub relay position")
	}
	return app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`UPDATE _nb_cdc_state SET value=value WHERE key='instance-failover-feed'`).Execute(); err != nil {
			return err
		}
		head, err := FeedCursor(tx)
		if err != nil {
			return err
		}
		if position <= head {
			return nil
		}
		if position-head != 1 {
			return errors.New("gap in elected-hub relay feed")
		}
		cur, err := p.Current(tx)
		if err != nil {
			return err
		}
		switch {
		case change != nil:
			// Stage rows already captured under the old roster first.
			if err := cur.Stage(tx); err != nil {
				return err
			}
			if err := p.applyMember(tx, *change); err != nil {
				return err
			}
		case w.Sender == p.LocalID && w.Epoch == p.Epoch:
			// Remembered so a copy made from this one knows where we were.
			if _, err := tx.DB().NewQuery(`UPDATE _nb_cdc_state SET value={:h} WHERE key='instance-failover-sent'`).Bind(dbx.Params{"h": w.Head}).Execute(); err != nil {
				return err
			}
		default:
			if _, err := cur.Apply(tx, w, func(tx core.App, r records.Record) error { return cur.Project(ctx, tx, r) }); err != nil {
				return err
			}
		}
		_, err = tx.DB().NewQuery(`UPDATE _nb_cdc_state SET value={:p} WHERE key='instance-failover-feed'`).Bind(dbx.Params{"p": position}).Execute()
		return err
	})
}
