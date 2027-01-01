// Package records persists causal record versions in the same database as the
// application. Both capture and projection must use the caller's transaction.
package records

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/instancesync/internal/causal"
)

// Record keeps lifecycle and data separately. A concurrent deletion hides the
// row but retains the conflicting values. Reusing its ID is an explicit edit,
// not something replication silently does for an ordinary update.
type Record struct {
	Collection string                  `json:"collection"`
	ID         string                  `json:"id"`
	Schema     string                  `json:"schema"`
	Presence   causal.Field            `json:"presence"`
	Fields     map[string]causal.Field `json:"fields"`
	Counters   map[string]Counter      `json:"counters,omitempty"`
	Sets       map[string]Set          `json:"sets,omitempty"`
}

// Local describes one authorized mutation captured from the local database.
type Local struct {
	Collection string
	ID         string
	Schema     string
	Operation  string
	Values     map[string]json.RawMessage
	Kinds      map[string]string // conflict-free fields, by name
}

func Install(app core.App) error {
	_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_instance_versions (
  collection TEXT NOT NULL, id TEXT NOT NULL, state TEXT NOT NULL, conflict INTEGER NOT NULL CHECK(conflict IN(0,1)),
  PRIMARY KEY(collection,id)
 ) WITHOUT ROWID, STRICT;
 CREATE INDEX IF NOT EXISTS _nb_instance_conflicts ON _nb_instance_versions(collection,id) WHERE conflict=1`).Execute()
	return err
}

func Load(app core.App, collection, id string) (Record, error) {
	var blob string
	err := app.DB().NewQuery(`SELECT state FROM _nb_instance_versions WHERE collection={:c} AND id={:i}`).Bind(dbx.Params{"c": collection, "i": id}).Row(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{Collection: collection, ID: id, Fields: map[string]causal.Field{}}, nil
	}
	if err != nil {
		return Record{}, err
	}
	var r Record
	if err := json.Unmarshal([]byte(blob), &r); err != nil {
		return Record{}, err
	}
	if err := r.validate(collection, id); err != nil {
		return Record{}, err
	}
	return r, nil
}

func (r Record) validate(collection, id string) error {
	if r.Collection != collection || r.ID != id || r.Schema == "" || len(r.Fields) > 500 || r.Fields == nil || (r.Presence.Live == [causal.MaxReplicas]*causal.Edit{}) {
		return errors.New("invalid replication record identity, schema or field count")
	}
	if err := r.Presence.Validate(); err != nil {
		return err
	}
	for _, e := range r.Presence.Live {
		if e != nil && string(e.Value) != "true" && string(e.Value) != "false" {
			return errors.New("invalid replication presence")
		}
	}
	for k, f := range r.Fields {
		if k == "" || k == "id" {
			return errors.New("invalid replication field name")
		}
		if err := f.Validate(); err != nil {
			return err
		}
	}
	if len(r.Counters)+len(r.Sets)+len(r.Fields) > 500 {
		return errors.New("invalid replication field count")
	}
	for k, c := range r.Counters {
		if _, both := r.Fields[k]; both || k == "" || k == "id" {
			return errors.New("invalid replication field name")
		}
		if err := c.validate(); err != nil {
			return err
		}
	}
	for k, s := range r.Sets {
		_, field := r.Fields[k]
		if _, counter := r.Counters[k]; field || counter || k == "" || k == "id" {
			return errors.New("invalid replication field name")
		}
		if err := s.validate(); err != nil {
			return err
		}
	}
	return nil
}

func save(app core.App, r Record) error {
	if err := r.validate(r.Collection, r.ID); err != nil {
		return err
	}
	blob, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = app.DB().NewQuery(`INSERT INTO _nb_instance_versions (collection,id,state,conflict) VALUES ({:c},{:i},{:s},{:f})
 ON CONFLICT(collection,id) DO UPDATE SET state=excluded.state,conflict=excluded.conflict`).Bind(dbx.Params{"c": r.Collection, "i": r.ID, "s": string(blob), "f": r.Conflicted()}).Execute()
	return err
}

func Capture(tx core.App, replica uint8, ch Local) (Record, error) {
	if ch.Collection == "" || ch.ID == "" || ch.Schema == "" {
		return Record{}, errors.New("missing local record identity")
	}
	r, err := Load(tx, ch.Collection, ch.ID)
	if err != nil {
		return Record{}, err
	}
	if r.Schema != "" && r.Schema != ch.Schema {
		return Record{}, errors.New("collection schema changed; snapshot or migration required")
	}
	r.Schema = ch.Schema
	switch ch.Operation {
	case "insert":
		// An insert carries the full projection, including explicit field values.
		if len(ch.Values) == 0 {
			return Record{}, errors.New("insert has no projected fields")
		}
		if r.Exists() {
			return Record{}, errors.New("insert conflicts with existing captured row")
		}
	case "update":
		if !r.Exists() {
			return Record{}, errors.New("update requires a verified prior snapshot or insert")
		}
	case "delete":
		if !r.Exists() {
			return Record{}, errors.New("delete requires a verified prior snapshot or insert")
		}
		if len(ch.Values) != 0 {
			return Record{}, errors.New("delete cannot carry field values")
		}
	default:
		return Record{}, errors.New("unknown record mutation")
	}
	presence := json.RawMessage(`true`)
	if ch.Operation == "delete" {
		presence = json.RawMessage(`false`)
	}
	r.Presence, err = r.Presence.Assign(replica, presence)
	if err != nil {
		return Record{}, err
	}
	for key, value := range ch.Values {
		if kind := ch.Kinds[key]; kind != "" {
			if err := r.capture(replica, key, kind, value); err != nil {
				return Record{}, fmt.Errorf("capture field %s: %w", key, err)
			}
			continue
		}
		r.Fields[key], err = r.Fields[key].Assign(replica, value)
		if err != nil {
			return Record{}, fmt.Errorf("capture field %s: %w", key, err)
		}
	}
	if err = save(tx, r); err != nil {
		return Record{}, err
	}
	return r, nil
}

// Within reports whether the record uses only the enrolled causal slots.
func (r Record) Within(slots int) bool {
	if !r.Presence.Within(slots) {
		return false
	}
	for _, f := range r.Fields {
		if !f.Within(slots) {
			return false
		}
	}
	for _, c := range r.Counters {
		for i := max(slots, 0); i < causal.MaxReplicas; i++ {
			if c.Up[i] != 0 || c.Down[i] != 0 {
				return false
			}
		}
	}
	for _, s := range r.Sets {
		for _, f := range s {
			if !f.Within(slots) {
				return false
			}
		}
	}
	return true
}

// Exists is false for a delete concurrent with an update. This retains the
// tombstone until both assignments are observed and a human resolves them.
func (r Record) Exists() bool {
	present := false
	for _, e := range r.Presence.Live {
		if e != nil {
			if string(e.Value) == "false" {
				return false
			}
			present = true
		}
	}
	return present
}

// Projection returns current values and whether owners need to review a
// conflict. When edits disagree we provisionally show the lowest active slot's value; the
// alternate value remains in the register until a new edit resolves it.
func (r Record) Projection() (map[string]json.RawMessage, bool) {
	projected := map[string]json.RawMessage{}
	conflict := disagrees(r.Presence)
	if !r.Exists() {
		return projected, conflict
	}
	for name, field := range r.Fields {
		conflict = conflict || disagrees(field)
		for _, e := range field.Live {
			if e != nil {
				if e.Value != nil {
					projected[name] = slices.Clone(e.Value)
				}
				break
			}
		}
	}
	r.projectKinds(projected)
	return projected, conflict
}

// Conflicted detects a retained concurrent assignment without building the projection.
func (r Record) Conflicted() bool {
	if disagrees(r.Presence) {
		return true
	}
	if !r.Exists() {
		return false
	}
	for _, f := range r.Fields {
		if disagrees(f) {
			return true
		}
	}
	return false
}

func disagrees(field causal.Field) bool {
	var first *causal.Edit
	for _, e := range field.Live {
		if e == nil {
			continue
		}
		if first == nil {
			first = e
			continue
		}
		if !slices.Equal(first.Value, e.Value) {
			return true
		}
	}
	return false
}

// Merge stores the union of a local and remote causal record. The caller is
// responsible for checking the remote collection/fields against the agreed
// scope and applying the returned projection in the same transaction.
func Merge(tx core.App, in Record) (Record, error) {
	if err := in.validate(in.Collection, in.ID); err != nil {
		return Record{}, err
	}
	local, err := Load(tx, in.Collection, in.ID)
	if err != nil {
		return Record{}, err
	}
	if local.Schema != "" && local.Schema != in.Schema {
		return Record{}, errors.New("peer record schema does not match")
	}
	local.Schema = in.Schema
	local.Presence, err = causal.Join(local.Presence, in.Presence)
	if err != nil {
		return Record{}, err
	}
	for key, val := range in.Fields {
		local.Fields[key], err = causal.Join(local.Fields[key], val)
		if err != nil {
			return Record{}, fmt.Errorf("merge field %s: %w", key, err)
		}
	}
	if err := local.mergeKinds(in); err != nil {
		return Record{}, err
	}
	if err := save(tx, local); err != nil {
		return Record{}, err
	}
	return local, nil
}

// Validate checks a record received from another copy without writing it.
func (r Record) Validate() error { return r.validate(r.Collection, r.ID) }
