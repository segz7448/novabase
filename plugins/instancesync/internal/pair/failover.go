package pair

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

// ContractID names this exact group, scope and set of member epochs.
func (p Pair) ContractID() string { return p.contractID() }

// ValidateIngress checks everything that can be checked about a window before
// it becomes an immutable entry of the replicated feed. A malformed window
// that reached the feed would stop every copy at that position.
func (p Pair) ValidateIngress(app core.App, w Window) error {
	p, err := p.Current(app)
	if err != nil {
		return err
	}
	if err := p.ValidateWindow(w); err != nil {
		return err
	}
	for _, r := range w.Records {
		if err := r.Validate(); err != nil {
			return err
		}
	}
	keys, err := p.activeFiles(app, w.Records)
	if err != nil {
		return err
	}
	if len(keys) != len(w.Attachments) {
		return errors.New("attachment manifest does not match replicated rows")
	}
	total := 0
	for _, a := range w.Attachments {
		key := fileKey{a.Collection, a.Record, a.Name}
		if _, ok := keys[key]; !ok {
			return errors.New("unexpected or duplicate replicated attachment")
		}
		delete(keys, key)
		total += len(a.Bytes)
		if len(a.Bytes) == 0 || len(a.Bytes) > maxFile || total > maxFileWindow || a.Digest != digest(a.Bytes) {
			return errors.New("replication attachment failed digest or size check")
		}
	}
	return nil
}

// MarkDurable returns the feed position that is safe to report to the voters.
// Ordinary app writes use synchronous=NORMAL, which may lose the newest commits
// on power failure. One FULL commit on the same WAL makes every earlier applied
// frame durable, so voters may discard their copies. It writes only when the
// applied cursor has moved.
func MarkDurable(ctx context.Context, app core.App) (int64, error) {
	var durable, applied int64
	err := app.ConcurrentDB().NewQuery(`SELECT
		(SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-failover-durable'),
		(SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-failover-feed')`).Row(&durable, &applied)
	if err != nil || applied <= durable {
		return durable, err
	}
	// Use the app's single writer so this commit queues behind app
	// transactions instead of invalidating one that is already open.
	db, ok := app.NonconcurrentDB().(*dbx.DB)
	if !ok {
		return 0, errors.New("durable cursor needs the primary SQLite pool")
	}
	conn, err := db.DB().Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	var original int
	if err := conn.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&original); err != nil {
		return 0, err
	}
	defer func() {
		if _, err := conn.ExecContext(context.Background(), fmt.Sprintf("PRAGMA synchronous=%d", original)); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	if _, err := conn.ExecContext(ctx, `PRAGMA synchronous=FULL`); err != nil {
		return 0, err
	}
	err = conn.QueryRowContext(ctx, `UPDATE _nb_cdc_state SET value=(SELECT value FROM _nb_cdc_state WHERE key='instance-failover-feed')
		WHERE key='instance-failover-durable' RETURNING CAST(value AS INTEGER)`).Scan(&durable)
	return durable, err
}

// MemberChange adds a writer to a running elected group, or removes one. It
// travels in the shared feed, so every copy learns it at the same position.
// The first three slots vote and never change.
type MemberChange struct {
	Slot   uint8  `json:"slot"`
	Node   string `json:"node,omitempty"`
	Epoch  string `json:"epoch,omitempty"`
	Remove bool   `json:"remove,omitempty"`
}
