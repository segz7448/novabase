package pair

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/cdc"
	"github.com/segz7448/novabase/plugins/instancesync/internal/records"
)

// Project writes a merged storage projection through NovaBase record
// validation and ordinary record hooks. The peer is treated as a trusted
// server, not an end-user client. Require local collection policy and file /
// relation storage to be checked by the enrollment layer before calling it.
func (p Pair) Project(ctx context.Context, tx core.App, r records.Record) error {
	col, err := tx.FindCollectionByNameOrId(r.Collection)
	if err != nil {
		return err
	}
	if col.Id != r.Collection || !col.IsBase() || col.System {
		return errors.New("peer projection requires a base application collection")
	}
	rec, err := tx.FindRecordById(col, r.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	fresh := errors.Is(err, sql.ErrNoRows)
	if !r.Exists() {
		if fresh {
			return nil
		}
		return tx.DeleteWithContext(ctx, rec)
	}
	if fresh {
		rec = core.NewRecord(col)
		rec.Id = r.ID
	}
	values, _ := r.Projection()
	changed := fresh
	permitted, ok := p.Scope[r.Collection]
	if !ok || permitted.Schema != r.Schema {
		return errors.New("peer projection does not match the enrolled schema")
	}
	for name := range permitted.Fields {
		f := col.Fields.GetByName(name)
		if f == nil || f.GetSystem() || f.GetHidden() || name == "id" {
			return errors.New("peer field is no longer writable")
		}
		raw, present := values[name]
		if !present {
			return fmt.Errorf("peer row missing projection field %s", name)
		}
		var v any
		if file, ok := f.(*core.FileField); ok {
			v, err = toFiles(tx, rec, file, raw)
		} else {
			v, err = toRecordValue(f, raw)
		}
		if err != nil {
			return fmt.Errorf("decode peer field %s: %w", name, err)
		}
		next, err := f.PrepareValue(rec, v)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(rec.GetRaw(name), next) {
			rec.SetRaw(name, next)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return tx.SaveWithContext(ctx, rec)
}

// CDC carries the on-disk SQLite representation. Project expects the same
// types as raw storage rather than accepting the broad coercions used by
// interactive inputs (for example, a text string must not become a number).
func toRecordValue(f core.Field, raw json.RawMessage) (any, error) {
	var value any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	bad := func() (any, error) { return nil, fmt.Errorf("unexpected SQLite value for %s field", f.Type()) }
	switch f.Type() {
	case "text", "editor", "email", "url", "date", "select":
		s, ok := value.(string)
		if !ok {
			return bad()
		}
		return s, nil
	case "number":
		n, ok := value.(json.Number)
		if !ok {
			return bad()
		}
		return n.Float64()
	case "bool":
		n, ok := value.(json.Number)
		if !ok || n != "0" && n != "1" {
			return bad()
		}
		return n == "1", nil
	case "json":
		if value == nil {
			return nil, nil
		}
		if _, ok := value.(json.Number); ok {
			return raw, nil
		} // SQLite JSON has numeric affinity.
		s, ok := value.(string)
		if !ok || !json.Valid([]byte(s)) {
			return bad()
		}
		return json.RawMessage(s), nil
	default:
		return bad()
	}
}

// Resolve applies and queues an explicit owner resolution atomically. Drain
// pending local edits first so a previously reviewed version cannot overwrite
// a change that arrived while the conflict was being reviewed.
func (p Pair) Resolve(ctx context.Context, app core.App, collection, id, expected string, choices map[string]uint8) error {
	if _, ok := p.Scope[collection]; !ok {
		return errors.New("collection is not selected for replication")
	}
	return cdc.WithOrigin(app, resolutionOrigin, func(tx core.App) error {
		if err := p.Stage(tx); err != nil {
			return err
		}
		r, err := records.Resolve(tx, p.Slot, collection, id, expected, choices)
		if err != nil {
			return err
		}
		if err := p.Project(ctx, tx, r); err != nil {
			return err
		}
		items := []records.Record{r}
		if err := p.enqueue(tx, items); err != nil {
			return err
		}
		return p.pruneAttachments(tx, items)
	})
}
