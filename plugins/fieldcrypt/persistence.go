package fieldcrypt

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
)

const storagePrefix = "enc:v2:"

type storageCodec struct{}

func (storageCodec) Encode(app core.App, rec *core.Record, data map[string]any) error {
	rules, err := rulesFor(app, rec.Collection().Name)
	if err != nil || len(rules) == 0 {
		return err
	}
	for _, r := range rules {
		if _, present := data[r.Field]; !present {
			continue
		}
		v := rec.GetString(r.Field)
		if storageBlank(r.Collection, r.Field, v) {
			continue
		}
		key, err := masterKey()
		if err != nil {
			return err
		}
		data[r.Field], err = sealStorage(key, r.Collection, r.Field, rec.Id, v)
		if err != nil {
			return err
		}
	}
	return nil
}

func (storageCodec) Decode(app core.App, records []*core.Record) error {
	rules, err := rulesFor(app, records[0].Collection().Name)
	if err != nil || len(rules) == 0 {
		return err
	}
	for _, rec := range records {
		for _, r := range rules {
			v := rec.GetString(r.Field)
			if storageBlank(r.Collection, r.Field, v) {
				continue
			}
			key, err := masterKey()
			if err != nil {
				return err
			}
			plain, err := openStorage(key, r.Collection, r.Field, rec.Id, v)
			if err != nil {
				return errors.New("protected record failed storage authentication")
			}
			rec.Set(r.Field, plain)
		}
		if err := rec.PostScan(); err != nil {
			return err
		}
	}
	return nil
}

func jsonEnvelope(collection, field string) bool {
	return (collection == "_nb_hooks" && field == "headers") || (collection == "_nb_audit" && field == "diff")
}

func storageBlank(collection, field, value string) bool {
	if value == "" || (jsonEnvelope(collection, field) && (value == "null" || value == "{}")) {
		return true
	}
	if collection == "_nb_audit" && field == "diff" {
		// Redacted field names with true markers carry no previous/new values.
		var markers map[string]bool
		if value[0] == '{' && json.Unmarshal([]byte(value), &markers) == nil {
			for _, v := range markers {
				if !v {
					return false
				}
			}
			return true
		}
	}
	return false
}

func aad(collection, field, id string) string { return collection + "\x00" + field + "\x00" + id }

func sealStorage(key []byte, collection, field, id, plaintext string) (string, error) {
	sealed, err := seal(key, storagePrefix, aad(collection, field, id), plaintext)
	if err == nil && jsonEnvelope(collection, field) {
		sealed = strconv.Quote(sealed)
	}
	return sealed, err
}

func openStorage(key []byte, collection, field, id, value string) (string, error) {
	if jsonEnvelope(collection, field) {
		var err error
		value, err = strconv.Unquote(value)
		if err != nil {
			return "", err
		}
	}
	return open(key, storagePrefix, aad(collection, field, id), value)
}

func ident(s string) string   { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func literal(s string) string { return `'` + strings.ReplaceAll(s, `'`, `''`) + `'` }

func triggerName(r Rule, op string) string {
	digest := sha256.Sum256([]byte(r.Collection + "\x00" + r.Field))
	return "_nb_crypt_" + hex.EncodeToString(digest[:16]) + "_" + strings.ToLower(op)
}

func guards(app core.App, r Rule, install bool) error {
	for _, op := range []string{"INSERT", "UPDATE"} {
		name := ident(triggerName(r, op))
		stmt := "DROP TRIGGER IF EXISTS " + name
		if install {
			stmt = "CREATE TRIGGER IF NOT EXISTS " + name + " BEFORE " + op + " ON " + ident(r.Collection) +
				" WHEN nb_crypt_storage_valid(" + literal(r.Collection) + "," + literal(r.Field) + ",NEW.id,NEW." + ident(r.Field) +
				") != 1 BEGIN SELECT RAISE(ABORT,'protected field requires authenticated ciphertext'); END"
		}
		if _, err := app.DB().NewQuery(stmt).Execute(); err != nil {
			return err
		}
	}
	return nil
}

// rewrite is bounded in memory, runs inside the same SQLite write transaction
// as the rule change, and leaves all rows untouched on an authentication error.
func rewrite(app core.App, r Rule, encrypt bool, legacyCollection string) (int, error) {
	var key []byte
	last := ""
	n := 0
	ct, ft := ident(r.Collection), ident(r.Field)
	for {
		var rows []struct {
			ID    string `db:"id"`
			Value string `db:"v"`
		}
		q := "SELECT id," + ft + " AS v FROM " + ct + " WHERE id>{:last} AND " + ft + "!='' ORDER BY id LIMIT 500"
		if err := app.DB().NewQuery(q).Bind(dbx.Params{"last": last}).All(&rows); err != nil {
			return n, err
		}
		if len(rows) == 0 {
			return n, nil
		}
		for _, row := range rows {
			last = row.ID
			if storageBlank(r.Collection, r.Field, row.Value) {
				continue
			}
			if key == nil {
				var err error
				key, err = masterKey()
				if err != nil {
					return n, err
				}
			}
			var v string
			var err error
			if encrypt {
				plain := row.Value
				if legacyCollection != "" && strings.HasPrefix(plain, prefix) {
					plain, err = open(key, prefix, legacyCollection+"."+r.Field, plain)
					if err != nil {
						return n, errors.New("legacy field ciphertext could not be authenticated; no rows were changed")
					}
				}
				v, err = sealStorage(key, r.Collection, r.Field, row.ID, plain)
			} else {
				v, err = openStorage(key, r.Collection, r.Field, row.ID, row.Value)
			}
			if err != nil {
				return n, errors.New("field migration could not authenticate or seal a value; no rows were changed")
			}
			if _, err := app.DB().NewQuery("UPDATE " + ct + " SET " + ft + "={:v} WHERE id={:id}").Bind(dbx.Params{"v": v, "id": row.ID}).Execute(); err != nil {
				return n, err
			}
			n++
		}
	}
}

const lookupRule = "SELECT collection,field,created,storage_version FROM " + table

func rulesFor(app core.App, collection string) ([]Rule, error) {
	var rows []Rule
	err := app.DB().NewQuery(lookupRule + " WHERE collection={:collection} ORDER BY field").Bind(dbx.Params{"collection": collection}).All(&rows)
	return rows, err
}

func allRules(app core.App) ([]Rule, error) {
	var rows []Rule
	err := app.DB().NewQuery(lookupRule + " ORDER BY collection,field").All(&rows)
	return rows, err
}

func provision(app core.App) error {
	if !storageDBSupported() {
		return errors.New("field protection requires the NovaBase SQLite driver")
	}
	return app.RunInTransaction(func(tx core.App) error {
		db := tx.DB()
		_, err := db.NewQuery(`CREATE TABLE IF NOT EXISTS _nb_crypt_rules (
  collection TEXT NOT NULL, field TEXT NOT NULL, created INTEGER NOT NULL,
  storage_version INTEGER NOT NULL DEFAULT 1, PRIMARY KEY(collection,field));`).Execute()
		if err != nil {
			return err
		}
		var n int
		if err := db.NewQuery(`SELECT COUNT(*) FROM pragma_table_info('_nb_crypt_rules') WHERE name='storage_version'`).Row(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := db.NewQuery(`ALTER TABLE _nb_crypt_rules ADD COLUMN storage_version INTEGER NOT NULL DEFAULT 1`).Execute(); err != nil {
				return err
			}
		}
		rules, err := allRules(tx)
		if err != nil {
			return err
		}
		for _, r := range rules {
			col, err := tx.FindCollectionByNameOrId(r.Collection)
			if err != nil || !validField(col, r.Field) {
				return errors.New("protected field no longer matches the schema; repair before starting")
			}
			if r.Version == 1 {
				legacy := r.Collection
				r.Collection = col.Name
				if legacy != col.Name {
					if _, err := db.NewQuery("UPDATE " + table + " SET collection={:canonical} WHERE collection={:old} AND field={:f}").Bind(dbx.Params{"canonical": r.Collection, "old": legacy, "f": r.Field}).Execute(); err != nil {
						return errors.New("conflicting legacy field rules; repair before starting")
					}
				}
				if err := scrubChangeLog(tx, col.Id, r.Field); err != nil {
					return err
				}
				if _, err := rewrite(tx, r, true, legacy); err != nil {
					return fmt.Errorf("migrate protection for %s.%s: %w", r.Collection, r.Field, err)
				}
				if err := scrubOldValues(tx, col.Id, r.Field); err != nil {
					return err
				}
				if _, err := db.NewQuery("UPDATE " + table + " SET storage_version=2 WHERE collection={:c} AND field={:f}").Bind(dbx.Params{"c": r.Collection, "f": r.Field}).Execute(); err != nil {
					return err
				}
			} else if r.Version != 2 || col.Name != r.Collection {
				return errors.New("unsupported protected-field storage version")
			}
			if err := dropLegacyFTS(tx, col.Id, r.Field); err != nil {
				return err
			}
			if err := guards(tx, r, true); err != nil {
				return err
			}
			if err := verifyExistingKey(tx, r); err != nil {
				return fmt.Errorf("open protection for %s.%s: %w", r.Collection, r.Field, err)
			}
		}
		return nil
	})
}

// Verify a small sample at startup even when there is no migration pending.
// Every protected row is authenticated on read and by the database write guard.
// Remove plaintext copies of a newly protected field from the change log. The
// rewrite that follows logs the ciphertext again.
func scrubChangeLog(app core.App, collectionID, field string) error {
	if !app.HasTable("_nb_changes") {
		return nil
	}
	if _, err := app.DB().NewQuery("UPDATE _nb_changes SET data=json_remove(data,{:p}) WHERE collection={:c} AND data!=''").
		Bind(dbx.Params{"c": collectionID, "p": `$."` + field + `"`}).Execute(); err != nil {
		return err
	}
	return scrubOldValues(app, collectionID, field)
}

// scrubOldValues removes a protected field from the change log before-images.
// It must also run after a rewrite, which logs the replaced plaintext there.
func scrubOldValues(app core.App, collectionID, field string) error {
	if !app.HasTable("_nb_changes") {
		return nil
	}
	var n int
	if err := app.DB().NewQuery("SELECT count(*) FROM pragma_table_info('_nb_changes') WHERE name='old_data'").Row(&n); err != nil || n == 0 {
		return err
	}
	_, err := app.DB().NewQuery("UPDATE _nb_changes SET old_data=json_remove(old_data,{:p}) WHERE collection={:c} AND old_data!=''").
		Bind(dbx.Params{"c": collectionID, "p": `$."` + field + `"`}).Execute()
	return err
}

// Remove existing copies in the built-in FTS index in the same transaction
// as an enrollment. FTS rebuilds only the still-searchable fields.
func dropLegacyFTS(app core.App, collectionID, field string) error {
	table := "_nb_fts_" + collectionID
	var count int
	if err := app.DB().NewQuery("SELECT COUNT(*) FROM pragma_table_info({:t}) WHERE name={:f}").Bind(dbx.Params{"t": table, "f": field}).Row(&count); err != nil {
		return err
	}
	if count == 0 {
		return nil
	}
	for _, op := range []string{"insert", "update", "delete"} {
		if _, err := app.DB().NewQuery("DROP TRIGGER IF EXISTS " + ident(table+"_txfts1_"+op)).Execute(); err != nil {
			return err
		}
	}
	for _, target := range []string{table, table + "_map", table + "_txfts1"} {
		if _, err := app.DB().NewQuery("DROP TABLE IF EXISTS " + ident(target)).Execute(); err != nil {
			return err
		}
	}
	return nil
}

func verifyExistingKey(app core.App, r Rule) error {
	var id, value string
	ct, ft := ident(r.Collection), ident(r.Field)
	q := "SELECT id," + ft + " FROM " + ct + " WHERE " + ft + " IS NOT NULL AND " + ft + " != ''"
	if jsonEnvelope(r.Collection, r.Field) {
		q += " AND substr(" + ft + ",1,8)=" + literal(`"`+storagePrefix)
	}
	if err := app.DB().NewQuery(q+" LIMIT 1").Row(&id, &value); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	key, err := masterKey()
	if err != nil {
		return err
	}
	if _, err := openStorage(key, r.Collection, r.Field, id, value); err != nil {
		return errors.New("stored value could not be authenticated")
	}
	return nil
}

func enroll(app core.App, col *core.Collection, field string) (int, error) {
	var n int
	err := app.RunInTransaction(func(tx core.App) error {
		if tx.HasTable("_nb_instance_scope") {
			var found int
			err := tx.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM _nb_instance_scope WHERE collection={:c} AND field={:f})`).Bind(dbx.Params{"c": col.Id, "f": field}).Row(&found)
			if err != nil {
				return err
			}
			if found != 0 {
				return errors.New("cannot protect a field while it is enrolled in instance sync")
			}
		}
		if tx.HasTable("_nb_incremental_views") {
			var found int
			err := tx.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM _nb_incremental_views WHERE collection_id={:c} AND group_field={:f})`).Bind(dbx.Params{"c": col.Id, "f": field}).Row(&found)
			if err != nil {
				return err
			}
			if found != 0 {
				return errors.New("drop the materialized view before protecting its group field")
			}
		}
		r := Rule{Collection: col.Name, Field: field}
		result, err := tx.DB().NewQuery("INSERT OR IGNORE INTO " + table + "(collection,field,created,storage_version) VALUES({:c},{:f},{:now},2)").Bind(dbx.Params{"c": r.Collection, "f": r.Field, "now": time.Now().UnixMilli()}).Execute()
		if err != nil {
			return err
		}
		added, err := result.RowsAffected()
		if err != nil || added == 0 {
			return err
		}
		if err := scrubChangeLog(tx, col.Id, r.Field); err != nil {
			return err
		}
		n, err = rewrite(tx, r, true, "")
		if err != nil {
			return err
		}
		if err := scrubOldValues(tx, col.Id, r.Field); err != nil {
			return err
		}
		if err := dropLegacyFTS(tx, col.Id, r.Field); err != nil {
			return err
		}
		return guards(tx, r, true)
	})
	return n, err
}

// EnrollRequired ensures a system field is always protected. It never disables
// protection or rewrites existing values in the absence of a valid key.
func EnrollRequired(app core.App, collection, field string) error {
	if app.Store().Get(activeKey) == nil {
		return errors.New("required record storage protection is unavailable")
	}
	col, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		return err
	}
	if !validField(col, field) {
		return errors.New("invalid required storage field")
	}
	_, err = enroll(app, col, field)
	return err
}

// StoredProtection checks enrollment even if this process is not using a key.
// New secondary stores must not index protected values in either case.
func StoredProtection(app core.App, collection, field string) (bool, error) {
	if !app.HasTable(table) {
		return false, nil
	}
	var found int
	err := app.DB().NewQuery("SELECT EXISTS(SELECT 1 FROM " + table + " WHERE collection={:c} AND field={:f})").Bind(dbx.Params{"c": collection, "f": field}).Row(&found)
	return found != 0, err
}

// ProtectedFields supplies a fail-closed redaction policy for secondary stores.
func ProtectedFields(app core.App, collection string) (map[string]bool, error) {
	if _, ok := app.Store().Get(activeKey).(bool); !ok {
		return nil, nil
	}
	rules, err := rulesFor(app, collection)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range rules {
		out[r.Field] = true
	}
	return out, nil
}

func protectSchema(app core.App) {
	app.OnCollectionUpdateExecute().Bind(&hook.Handler[*core.CollectionEvent]{Priority: -200, Func: func(e *core.CollectionEvent) error {
		if e.App.Store().Get(activeKey) == nil {
			return e.Next()
		}
		old, err := e.App.FindCollectionByNameOrId(e.Collection.Id)
		if err != nil {
			return err
		}
		rules, err := rulesFor(e.App, old.Name)
		if err != nil {
			return err
		}
		for _, r := range rules {
			prior, next := old.Fields.GetByName(r.Field), e.Collection.Fields.GetByName(r.Field)
			if old.Name != e.Collection.Name || !validField(e.Collection, r.Field) || prior == nil || next == nil || prior.GetId() != next.GetId() || prior.Type() != next.Type() {
				return errors.New("cannot rename or replace a protected field or collection")
			}
		}
		return e.Next()
	}})
	app.OnCollectionDeleteExecute().Bind(&hook.Handler[*core.CollectionEvent]{Priority: -200, Func: func(e *core.CollectionEvent) error {
		if e.App.Store().Get(activeKey) == nil {
			return e.Next()
		}
		rules, err := rulesFor(e.App, e.Collection.Name)
		if err != nil {
			return err
		}
		if len(rules) != 0 {
			return errors.New("cannot delete a collection with protected fields")
		}
		return e.Next()
	}})
}
