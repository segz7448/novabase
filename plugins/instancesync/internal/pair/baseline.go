package pair

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/cdc"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"github.com/segz7448/novabase/plugins/instancesync/internal/fingerprint"
	"github.com/segz7448/novabase/plugins/instancesync/internal/records"
)

const maxBaselineBytes = 128 << 20

var namePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,99}$`)

// Baseline sets up one side of a new pair from a verified, already-present
// identical dataset. No network transfer or overwrite is performed. Verify a
// real snapshot on both nodes before starting the transport. One-time only.
// Schema and permissions remain owner-managed; this does not sync auth or
// system state.
func (p Pair) Baseline(ctx context.Context, app core.App, expected string) (fingerprint.Snapshot, error) {
	if b, err := hex.DecodeString(expected); err != nil || len(b) != 32 {
		return fingerprint.Snapshot{}, errors.New("expected baseline SHA-256 is required")
	}
	var proof fingerprint.Snapshot
	err := app.RunInTransaction(func(tx core.App) error {
		if err := Install(tx); err != nil {
			return err
		}
		// This write obtains the database writer lock before examining records.
		// Existing pairing must fail, not seed over a cursor.
		if err := p.Enroll(tx, 0); err != nil {
			return err
		}
		if _, err := cdc.SetConsumerBaseline(tx, consumer); err != nil {
			return err
		}
		for id, projection := range p.Scope {
			for field := range projection.Fields {
				if _, err := tx.DB().NewQuery(`INSERT INTO _nb_instance_scope (collection,field) VALUES ({:c},{:f})`).Bind(dbx.Params{"c": id, "f": field}).Execute(); err != nil {
					return err
				}
			}
		}
		scope, err := p.snapshotScope(tx)
		if err != nil {
			return err
		}
		db, ok := tx.ConcurrentDB().(*dbx.Tx)
		if !ok {
			return errors.New("baseline is not a primary database transaction")
		}
		verifiedFiles := map[fileKey]string{}
		var budget, rows int
		for _, table := range scope {
			if err := p.seed(ctx, tx, table, verifiedFiles, &budget, &rows); err != nil {
				return err
			}
		}
		cleanup, err := bindFileProof(ctx, tx, scope, verifiedFiles)
		if err != nil {
			return err
		}
		defer cleanup()
		proof, err = fingerprint.Read(ctx, db, scope)
		if err != nil {
			return err
		}
		if proof.Digest != expected {
			return errors.New("baseline fingerprint does not match the verified snapshot")
		}
		manifest, err := json.Marshal(p)
		if err != nil {
			return err
		}
		_, err = tx.DB().NewQuery(`INSERT INTO _nb_cdc_state (key,value) VALUES ('instance-manifest',{:m})`).Bind(dbx.Params{"m": string(manifest)}).Execute()
		return err
	})
	if err != nil {
		return fingerprint.Snapshot{}, err
	}
	return proof, nil
}

// SnapshotScope includes only selected columns of non-system data tables.
// It is used for logical equality, not to attest matching view/update rules.
func (p Pair) snapshotScope(app core.App) ([]fingerprint.Scope, error) {
	if len(p.Scope) == 0 || len(p.Scope) > 64 {
		return nil, errors.New("invalid baseline scope")
	}
	out := make([]fingerprint.Scope, 0, len(p.Scope))
	for id, projection := range p.Scope {
		c, err := app.FindCollectionByNameOrId(id)
		if err != nil {
			return nil, err
		}
		if c.Id != id || !c.IsBase() || c.System || !namePattern.MatchString(c.Name) || strings.HasPrefix(c.Name, "_") || !cdc.Tracked(app, c) {
			return nil, errors.New("baseline requires a tracked application data table")
		}
		for _, field := range c.Fields {
			if number, ok := field.(*core.NumberField); ok && number.AutoNumber {
				return nil, errors.New("instance sync cannot enroll a collection with server-local auto-numbers")
			}
		}
		schema, err := cdc.SchemaID(app, c)
		if err != nil {
			return nil, err
		}
		if schema != projection.Schema {
			return nil, errors.New("stored table schema does not match baseline contract")
		}
		protected, err := fieldcrypt.ProtectedFields(app, c.Name)
		if err != nil {
			return nil, err
		}
		if len(projection.Fields) == 0 || len(projection.Fields) > 32 {
			return nil, errors.New("invalid baseline field count")
		}
		cols := make([]string, 0, len(projection.Fields))
		for name, allow := range projection.Fields {
			f := c.Fields.GetByName(name)
			if !allow || !namePattern.MatchString(name) || name == "id" || f == nil || f.GetSystem() || f.GetHidden() || protected[name] {
				return nil, fmt.Errorf("unsupported replicated field %s.%s", c.Name, name)
			}
			switch f.Type() {
			case "file":
				if app.Settings().S3.Enabled {
					return nil, errors.New("file replication currently requires independent local storage")
				}
			case "text", "editor", "number", "bool", "email", "url", "date", "json", "select":
			default:
				return nil, fmt.Errorf("field type %s needs a replication adapter", f.Type())
			}
			cols = append(cols, name)
		}
		slices.Sort(cols)
		out = append(out, fingerprint.Scope{Table: c.Name, Columns: cols, Schema: projection.Schema})
	}
	return out, nil
}

func (p Pair) seed(ctx context.Context, tx core.App, scope fingerprint.Scope, verified map[fileKey]string, budget, count *int) error {
	c, err := tx.FindCollectionByNameOrId(scope.Table)
	if err != nil {
		return err
	}
	// Column names come from snapshotScope's strict grammar, not from messages.
	args := make([]string, 0, 2*len(scope.Columns))
	for _, col := range scope.Columns {
		args = append(args, "'"+col+"'", `r."`+col+`"`)
	}
	q := `SELECT r.id AS id, json_object(` + strings.Join(args, ",") + `) AS payload FROM "` + scope.Table + `" r WHERE r.id COLLATE BINARY > {:last} ORDER BY r.id COLLATE BINARY LIMIT 100`
	type row struct {
		ID      string `db:"id"`
		Payload string `db:"payload"`
	}
	for last := ""; ; {
		var segment []row
		if err := tx.DB().NewQuery(q).WithContext(ctx).Bind(dbx.Params{"last": last}).All(&segment); err != nil {
			return err
		}
		if len(segment) == 0 {
			return nil
		}
		for _, r := range segment {
			*count++
			if *count > 100000 {
				return errors.New("baseline exceeds local seed limit")
			}
			last = r.ID
			vals := map[string]json.RawMessage{}
			if err := json.Unmarshal([]byte(r.Payload), &vals); err != nil {
				return err
			}
			// Both sides get the same initial dot. Slots start producing distinct
			// updates only after this shared baseline has been committed.
			captured, err := records.Capture(tx, 0, records.Local{Collection: c.Id, ID: r.ID, Schema: scope.Schema, Operation: "insert", Values: vals, Kinds: p.Scope[c.Id].Kinds})
			if err != nil {
				return err
			}
			attachments, err := p.stageAttachments(ctx, tx, []records.Record{captured}, true)
			if err != nil {
				return err
			}
			for _, a := range attachments {
				*budget += len(a.Bytes)
				if *budget > maxBaselineBytes {
					return errors.New("baseline exceeds local attachment seed budget")
				}
				verified[fileKey{a.Collection, a.Record, a.Name}] = a.Digest
			}
		}
	}
}

// ValidateBinding checks that a restart did not silently change replica
// identity, ordering, peer incarnation, or the field scope certified at seed.
func (p Pair) ValidateBinding(app core.App) error {
	var persisted string
	if err := app.DB().NewQuery(`SELECT value FROM _nb_cdc_state WHERE key='instance-manifest'`).Row(&persisted); err != nil {
		return err
	}
	got, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if persisted != string(got) {
		return errors.New("instance pair differs from the persisted baseline; account for pending edits and re-pair explicitly")
	}
	_, err = p.snapshotScope(app)
	return err
}

// Fingerprint checks the configured scope using a read-only SQLite transaction.
func (p Pair) Fingerprint(ctx context.Context, app core.App) (proof fingerprint.Snapshot, err error) {
	db, ok := app.ConcurrentDB().(*dbx.DB)
	if !ok {
		return proof, errors.New("fingerprint requires the app read pool")
	}
	scope, err := p.snapshotScope(app)
	if err != nil {
		return proof, err
	}
	cleanup, err := bindFileProof(ctx, app, scope, nil)
	if err != nil {
		return proof, err
	}
	defer cleanup()
	err = db.TransactionalContext(ctx, &sql.TxOptions{ReadOnly: true}, func(tx *dbx.Tx) error {
		var err error
		proof, err = fingerprint.Read(ctx, tx, scope)
		return err
	})
	return proof, err
}
