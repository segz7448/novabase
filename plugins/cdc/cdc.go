// Package cdc is NovaBase change data capture.
//
// SQLite triggers append one row to _nb_changes for every insert, update and
// delete on a tracked collection, inside the same transaction as the write.
// Record API calls, hooks, batch requests, imports and raw SQL are all captured,
// and a rolled back write leaves nothing behind.
//
// Capture is off until enabled. NOVABASE_CDC="*" tracks every application
// collection, NOVABASE_CDC="notes,tasks" tracks the named ones, "off" removes
// capture. The choice is saved in the database, so a later start or CLI command
// without the variable keeps capturing and leaves no gap.
//
// NOVABASE_CDC_BEFORE=1 also records the values that an update replaced and
// the row that a delete removed (saved in the database like the selection).
//
//	GET /api/novabase/changes?after={cursor}&limit=100&collection=notes&wait=25&until={head}
//
// The endpoint is superuser only. It returns changes in commit order.
package cdc

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
)

const (
	// Table is the change log table.
	Table = "_nb_changes"

	triggerPrefix  = "_nb_cdc_"
	maxWaitSeconds = 30
	maxLimit       = 1000
)

// Change is one committed row change.
type Change struct {
	Seq          int64  `db:"seq"`
	CollectionID string `db:"collection"`
	RecordID     string `db:"record_id"`
	Op           string `db:"op"` // insert, update or delete
	// Data holds the stored column values: all of them for an insert, only the
	// changed ones for an update and none for a delete.
	Data   string `db:"data"`
	At     int64  `db:"at"`     // unix milliseconds
	Origin string `db:"origin"` // empty for local writes
	// Schema identifies the set of columns the table had when the change was
	// written, so a consumer can tell that it replicates between two schemas.
	Schema string `db:"schema"`
	// Before holds the previous stored values: the changed columns of an update
	// or the whole row of a delete. Empty unless before-images are on.
	Before string `db:"old_data"`
}

// Values decodes the column values of the change.
func (c Change) Values() (map[string]any, error) {
	out := map[string]any{}
	if c.Data == "" {
		return out, nil
	}
	dec := json.NewDecoder(strings.NewReader(c.Data))
	dec.UseNumber()
	return out, dec.Decode(&out)
}

// BeforeValues decodes the previous column values of the change.
func (c Change) BeforeValues() (map[string]any, error) {
	return Change{Data: c.Before}.Values()
}

// Config configures the plugin.
type Config struct {
	// Collections is "", "off", "*" or a comma separated list of names.
	Collections string
	// RetentionDays is how long changes are kept (default 7).
	RetentionDays int
	// Before is "" (keep the saved choice), "1"/"on" or "0"/"off".
	Before string
}

type plugin struct {
	active    atomic.Bool
	hasBefore atomic.Bool // the log has the old_data column
	app       core.App
	retention time.Duration

	mu      sync.Mutex
	changed chan struct{} // closed and replaced when new changes may exist
}

const storeKey = "__nbCDC__"

func instance(app core.App) *plugin {
	p, _ := app.Store().Get(storeKey).(*plugin)
	return p
}

// Register registers change data capture.
func Register(app core.App, cfg Config) error {
	spec := strings.TrimSpace(cfg.Collections)
	before := ""
	switch strings.ToLower(strings.TrimSpace(cfg.Before)) {
	case "":
	case "1", "on", "true":
		before = "1"
	case "0", "off", "false":
		before = "0"
	default:
		return fmt.Errorf("NOVABASE_CDC_BEFORE: use 1 or 0, not %q", cfg.Before)
	}
	if cfg.RetentionDays <= 0 {
		cfg.RetentionDays = 7
	}
	p := &plugin{app: app, retention: time.Duration(cfg.RetentionDays) * 24 * time.Hour, changed: make(chan struct{})}
	app.Store().Set(storeKey, p)

	core.AddSchemaGuard(app, core.SchemaGuard{
		Before: func(tx core.App, c *core.Collection) error {
			return dropTriggers(tx, c.Id)
		},
		After: func(tx core.App, c *core.Collection) error {
			ok, err := tracked(tx, c)
			if err != nil || !ok {
				return err
			}
			return installTriggers(tx, c)
		},
	})

	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if err := setup(e.App, spec, before); err != nil {
			return err
		}
		ok, err := hasBeforeColumn(e.App)
		if err != nil {
			return err
		}
		p.hasBefore.Store(ok)
		p.active.Store(Enabled(e.App))
		return nil
	})

	notify := func(e *core.RecordEvent) error {
		if p.active.Load() {
			p.wake()
		}
		return e.Next()
	}
	app.OnRecordAfterCreateSuccess().BindFunc(notify)
	app.OnRecordAfterUpdateSuccess().BindFunc(notify)
	app.OnRecordAfterDeleteSuccess().BindFunc(notify)

	app.OnCollectionAfterDeleteSuccess().BindFunc(func(e *core.CollectionEvent) error {
		// the table (and its triggers) are gone, drop its saved selection.
		if !p.active.Load() {
			return e.Next()
		}
		if _, err := e.App.DB().NewQuery("DELETE FROM _nb_cdc_collections WHERE id={:id}").Bind(dbx.Params{"id": e.Collection.Id}).Execute(); err != nil {
			e.App.Logger().Warn("cdc: failed to forget a deleted collection", "error", err)
		}
		return e.Next()
	})

	app.OnServe().Bind(&hook.Handler[*core.ServeEvent]{Func: func(e *core.ServeEvent) error {
		e.Router.GET("/api/novabase/changes", p.list).Bind(apis.RequireSuperuserAuth())
		if Enabled(e.App) {
			p.schedulePrune()
		}
		return e.Next()
	}})
	return nil
}

// Enabled reports whether capture is on.
func Enabled(app core.App) bool {
	var mode string
	err := app.DB().NewQuery("SELECT value FROM _nb_cdc_state WHERE key='mode'").Row(&mode)
	return err == nil && mode != "off"
}

func ensureTables(app core.App) error {
	for _, q := range []string{
		// AUTOINCREMENT: a sequence number is never reused, even after pruning.
		`CREATE TABLE IF NOT EXISTS _nb_changes(seq INTEGER PRIMARY KEY AUTOINCREMENT, collection TEXT NOT NULL, record_id TEXT NOT NULL, op TEXT NOT NULL, data TEXT NOT NULL, at INTEGER NOT NULL, origin TEXT NOT NULL, schema TEXT NOT NULL)`,
		// Retention removes a sequence prefix. An at index costs work at
		// every write, despite being unnecessary on the read hot path.
		`DROP INDEX IF EXISTS _nb_changes_at`,
		`CREATE TABLE IF NOT EXISTS _nb_cdc_state(key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS _nb_cdc_collections(id TEXT PRIMARY KEY)`,
		`CREATE TABLE IF NOT EXISTS _nb_cdc_cursors(name TEXT PRIMARY KEY, seq INTEGER NOT NULL)`,
		// holds the origin of the writes of the current transaction, see WithOrigin
		`CREATE TABLE IF NOT EXISTS _nb_cdc_ctx(origin TEXT NOT NULL)`,
	} {
		if _, err := app.DB().NewQuery(q).Execute(); err != nil {
			return err
		}
	}
	return nil
}

func hasBeforeColumn(app core.App) (bool, error) {
	var n int
	err := app.DB().NewQuery("SELECT count(*) FROM pragma_table_info('_nb_changes') WHERE name='old_data'").Row(&n)
	return n > 0, err
}

func beforeEnabled(app core.App) (bool, error) {
	var v string
	err := app.DB().NewQuery("SELECT value FROM _nb_cdc_state WHERE key='before'").Row(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return v == "1", err
}

func saveBefore(app core.App, before string) error {
	if before == "1" {
		ok, err := hasBeforeColumn(app)
		if err != nil {
			return err
		}
		if !ok {
			if _, err := app.DB().NewQuery("ALTER TABLE _nb_changes ADD COLUMN old_data TEXT NOT NULL DEFAULT ''").Execute(); err != nil {
				return err
			}
		}
	}
	_, err := app.DB().NewQuery("INSERT INTO _nb_cdc_state(key,value) VALUES('before',{:v}) ON CONFLICT(key) DO UPDATE SET value=excluded.value").Bind(dbx.Params{"v": before}).Execute()
	return err
}

func setup(app core.App, spec, before string) error {
	if spec == "" {
		// keep whatever was saved; don't create anything for users who never opted in
		if !app.HasTable("_nb_cdc_state") {
			return nil
		}
	}
	return app.RunInTransaction(func(tx core.App) error {
		if err := ensureTables(tx); err != nil {
			return err
		}
		if spec != "" {
			if err := saveSelection(tx, spec); err != nil {
				return err
			}
		}
		if before != "" {
			if err := saveBefore(tx, before); err != nil {
				return err
			}
		}
		cols, err := tx.FindAllCollections()
		if err != nil {
			return err
		}
		for _, c := range cols {
			ok, err := tracked(tx, c)
			if err != nil {
				return err
			}
			// reinstall on every start so triggers always match the current columns
			if err := dropTriggers(tx, c.Id); err != nil {
				return err
			}
			if c.IsAuth() {
				if _, err := tx.DB().NewQuery(`UPDATE _nb_changes SET data=json_remove(data,'$.password','$.tokenKey') WHERE collection={:c} AND data!='' AND (json_type(data,'$.password') IS NOT NULL OR json_type(data,'$.tokenKey') IS NOT NULL)`).Bind(dbx.Params{"c": c.Id}).Execute(); err != nil {
					return err
				}
			}
			if ok {
				if err := installTriggers(tx, c); err != nil {
					return fmt.Errorf("cdc: %s: %w", c.Name, err)
				}
			}
		}
		return nil
	})
}

func saveSelection(app core.App, spec string) error {
	mode := "list"
	switch strings.ToLower(spec) {
	case "off":
		mode = "off"
	case "*":
		mode = "all"
	}
	var ids []string
	if mode == "list" {
		for _, name := range strings.Split(spec, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			if strings.HasPrefix(name, "_") {
				return fmt.Errorf("NOVABASE_CDC: %q is not an application collection", name)
			}
			c, err := app.FindCollectionByNameOrId(name)
			if err != nil {
				// not created yet (eg. by a pending migration): match it by name later
				app.Logger().Warn("cdc: collection does not exist yet", "name", name)
				ids = append(ids, strings.ToLower(name))
				continue
			}
			if !eligible(c) {
				return fmt.Errorf("NOVABASE_CDC: %q is not an application collection", name)
			}
			ids = append(ids, c.Id)
		}
		if len(ids) == 0 {
			return errors.New("NOVABASE_CDC: no collections listed")
		}
	}
	if _, err := app.DB().NewQuery("INSERT INTO _nb_cdc_state(key,value) VALUES('mode',{:m}) ON CONFLICT(key) DO UPDATE SET value=excluded.value").Bind(dbx.Params{"m": mode}).Execute(); err != nil {
		return err
	}
	if _, err := app.DB().NewQuery("DELETE FROM _nb_cdc_collections").Execute(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := app.DB().NewQuery("INSERT OR IGNORE INTO _nb_cdc_collections(id) VALUES({:id})").Bind(dbx.Params{"id": id}).Execute(); err != nil {
			return err
		}
	}
	return nil
}

func eligible(c *core.Collection) bool {
	return !c.System && !c.IsView() && !strings.HasPrefix(c.Name, "_")
}

func tracked(app core.App, c *core.Collection) (bool, error) {
	if !eligible(c) || !app.HasTable("_nb_cdc_state") {
		return false, nil
	}
	var mode string
	err := app.DB().NewQuery("SELECT value FROM _nb_cdc_state WHERE key='mode'").Row(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch mode {
	case "all":
		return true, nil
	case "list":
		// pin a selection made by name to the id, so it survives a rename
		if _, err := app.DB().NewQuery("UPDATE OR REPLACE _nb_cdc_collections SET id={:id} WHERE id={:n}").Bind(dbx.Params{"id": c.Id, "n": strings.ToLower(c.Name)}).Execute(); err != nil {
			return false, err
		}
		var n int
		err := app.DB().NewQuery("SELECT count(*) FROM _nb_cdc_collections WHERE id={:id}").Bind(dbx.Params{"id": c.Id}).Row(&n)
		return n > 0, err
	}
	return false, nil
}

// Tracked reports whether changes of c are captured.
func Tracked(app core.App, c *core.Collection) bool {
	ok, err := tracked(app, c)
	return err == nil && ok
}

func ident(s string) string   { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func literal(s string) string { return `'` + strings.ReplaceAll(s, `'`, `''`) + `'` }

func triggerName(collectionID, suffix string) string {
	return triggerPrefix + collectionID + "_" + suffix
}

func dropTriggers(app core.App, collectionID string) error {
	for _, s := range []string{"i", "u", "d", "k"} {
		if _, err := app.DB().NewQuery("DROP TRIGGER IF EXISTS " + ident(triggerName(collectionID, s))).Execute(); err != nil {
			return err
		}
	}
	return nil
}

// SchemaID describes the record's SQLite storage columns. Application-level
// policies, constraints, and field settings require a separate contract.
func SchemaID(app core.App, c *core.Collection) (string, error) {
	_, id, err := storageLayout(app, c)
	return id, err
}

func storageLayout(app core.App, c *core.Collection) ([]string, string, error) {
	// Include actual SQLite column definitions, not only names. A consumer
	// can identify incompatible stored-column versions before applying rows.
	var layout []struct {
		Name       string         `db:"name"`
		Type       string         `db:"type"`
		NotNull    int            `db:"notnull"`
		Default    sql.NullString `db:"dflt_value"`
		PrimaryKey int            `db:"pk"`
	}
	if err := app.DB().NewQuery(`SELECT name,type,"notnull",dflt_value,pk FROM pragma_table_info({:t}) ORDER BY name COLLATE BINARY`).Bind(dbx.Params{"t": c.Name}).All(&layout); err != nil {
		return nil, "", err
	}
	if len(layout) == 0 {
		return nil, "", errors.New("cdc: record table has no visible columns")
	}
	cols := make([]string, 0, len(layout))
	for _, col := range layout {
		cols = append(cols, col.Name)
	}
	layoutJSON, err := json.Marshal(layout)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(layoutJSON)
	return cols, "v2:" + hex.EncodeToString(sum[:16]), nil

}

func installTriggers(app core.App, c *core.Collection) error {
	cols, schemaID, err := storageLayout(app, c)
	if err != nil {
		return err
	}

	if len(cols) > 500 { // SQLite's compound SELECT limit
		return fmt.Errorf("cdc: %s has more than 500 columns", c.Name)
	}

	withBefore, err := beforeEnabled(app)
	if err != nil {
		return err
	}

	var all, fast, diff, any, oldAll, oldFast []string
	for _, col := range cols {
		if c.IsAuth() && (strings.EqualFold(col, core.FieldNamePassword) || strings.EqualFold(col, core.FieldNameTokenKey)) {
			continue
		}
		q := ident(col)
		all = append(all, "SELECT "+literal(col)+" AS k, NEW."+q+" AS v")
		fast = append(fast, literal(col), "NEW."+q)
		// compare the stored bytes so a case-only edit of a NOCASE column counts
		changed := "(NEW." + q + " IS NOT OLD." + q + " COLLATE BINARY)"
		o := ""
		if withBefore {
			o = ", OLD." + q + " AS o"
			oldAll = append(oldAll, "SELECT "+literal(col)+" AS k, OLD."+q+" AS v")
			oldFast = append(oldFast, literal(col), "OLD."+q)
		}
		diff = append(diff, "SELECT "+literal(col)+" AS k, NEW."+q+" AS v, "+changed+" AS changed"+o)
		any = append(any, changed)
	}

	const insert = "INSERT INTO _nb_changes(collection,record_id,op,data,at,origin,schema) "
	// julianday works on older SQLite builds too, so outside writers don't break
	const now = "CAST((julianday('now')-2440587.5)*86400000 AS INTEGER)"
	const origin = "COALESCE((SELECT origin FROM _nb_cdc_ctx LIMIT 1),'')"
	cid := literal(c.Id)
	schema := literal(schemaID)
	table := ident(c.Name)
	from := " FROM (" + strings.Join(all, " UNION ALL ") + ")"
	object := "json_group_object(k,v)"
	if len(fast) <= 126 { // keep support for older SQLite clients' 127 arg limit
		object = "json_object(" + strings.Join(fast, ",") + ")"
		from = ""
	}

	// without before-images the trigger SQL is exactly the plain form
	oldColumn, updateOld := "", ""
	deleteRow := "VALUES(" + cid + ",OLD.id,'delete',''," + now + "," + origin + "," + schema + ")"
	insertOld := insert
	if withBefore {
		oldColumn, updateOld = ",old_data", ",json_group_object(k,o)"
		insertOld = strings.Replace(insert, ",schema) ", ",schema"+oldColumn+") ", 1)
		oldObject, oldFrom := "json_group_object(k,v)", " FROM ("+strings.Join(oldAll, " UNION ALL ")+")"
		if len(oldFast) <= 126 {
			oldObject, oldFrom = "json_object("+strings.Join(oldFast, ",")+")", ""
		}
		deleteRow = "SELECT " + cid + ",OLD.id,'delete',''," + now + "," + origin + "," + schema + "," + oldObject + oldFrom
	}

	stmts := []string{
		// a changed primary key is a delete of the old id followed by an insert
		"CREATE TRIGGER " + ident(triggerName(c.Id, "k")) + " AFTER UPDATE OF id ON " + table +
			" WHEN NEW.id IS NOT OLD.id BEGIN " +
			insertOld + deleteRow + "; " +
			insert + "SELECT " + cid + ",NEW.id,'insert'," + object + "," + now + "," + origin + "," + schema + from + "; END",
		"CREATE TRIGGER " + ident(triggerName(c.Id, "i")) + " AFTER INSERT ON " + table + " BEGIN " +
			insert + "SELECT " + cid + ",NEW.id,'insert'," + object + "," + now + "," + origin + "," + schema + from + "; END",
		"CREATE TRIGGER " + ident(triggerName(c.Id, "u")) + " AFTER UPDATE ON " + table +
			" WHEN NEW.id IS OLD.id AND (" + strings.Join(any, " OR ") + ") BEGIN " +
			insertOld + "SELECT " + cid + ",NEW.id,'update',json_group_object(k,v)," + now + "," + origin + "," + schema + updateOld + " FROM (" + strings.Join(diff, " UNION ALL ") + ") WHERE changed; END",
		"CREATE TRIGGER " + ident(triggerName(c.Id, "d")) + " AFTER DELETE ON " + table + " BEGIN " +
			insertOld + deleteRow + "; END",
	}
	for _, s := range stmts {
		// executed on the raw builder: identifiers contain no dbx placeholders
		if _, err := app.NonconcurrentDB().NewQuery(s).Execute(); err != nil {
			return err
		}
	}
	return nil
}

// WithOrigin runs fn in a transaction and marks every change it makes as coming
// from origin, so that a replication consumer can skip its own echo.
func WithOrigin(app core.App, origin string, fn func(tx core.App) error) error {
	return app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery("INSERT INTO _nb_cdc_ctx(origin) VALUES({:o})").Bind(dbx.Params{"o": origin}).Execute(); err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			return err
		}
		_, err := tx.DB().NewQuery("DELETE FROM _nb_cdc_ctx").Execute()
		return err
	})
}

// Read returns up to limit changes after the cursor, optionally of one collection.
func Read(app core.App, after int64, limit int, collectionID string) ([]Change, error) {
	return ReadRange(app, after, math.MaxInt64, limit, collectionID)
}

func hasBefore(app core.App) bool {
	p := instance(app)
	return p != nil && p.hasBefore.Load()
}

// ReadRange is Read bounded by the sequence number until (inclusive). A limit
// can split a transaction; applying everything up to one [Head] value at once
// never does.
func ReadRange(app core.App, after, until int64, limit int, collectionID string) ([]Change, error) {
	if limit <= 0 || limit > maxLimit {
		limit = maxLimit
	}
	columns := "seq,collection,record_id,op,data,at,origin,schema"
	if hasBefore(app) {
		columns += ",old_data"
	}
	q := "SELECT " + columns + " FROM _nb_changes WHERE seq>{:a} AND seq<={:u}"
	if collectionID != "" {
		q += " AND collection={:c}"
	}
	out := []Change{}
	err := app.DB().NewQuery(q + " ORDER BY seq LIMIT {:l}").Bind(dbx.Params{"a": after, "u": until, "c": collectionID, "l": limit}).All(&out)
	return out, err
}

// ErrCursorExpired means retention has removed rows needed by the reader.
var ErrCursorExpired = errors.New("cdc cursor expired")

// ErrCursorAhead means the supplied position is not present in this database.
var ErrCursorAhead = errors.New("cdc cursor is ahead of the current log")

// ReadPage reads its retention watermark, head and rows from one SQLite
// snapshot. A page can split a transaction; consumers retaining atomicity
// must stage through a head observed on the first page, then apply together.
func ReadPage(app core.App, after, until int64, limit int, collectionID string) ([]Change, int64, error) {
	if limit <= 0 || limit > maxLimit {
		limit = maxLimit
	}
	args := dbx.Params{"after": after, "until": until, "limit": limit}
	q := `WITH bounds AS MATERIALIZED (
   SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name='_nb_changes'),0) AS live_head,
          COALESCE((SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='pruned'),0) AS floor
 ), window AS MATERIALIZED (
   SELECT * FROM _nb_changes WHERE seq > {:after} AND seq <= (SELECT CASE WHEN {:until}=0 THEN live_head ELSE min(live_head,{:until}) END FROM bounds)
     AND {:after} >= (SELECT floor FROM bounds)`
	if collectionID != "" {
		q += ` AND collection={:collection}`
		args["collection"] = collectionID
	}
	q += ` ORDER BY seq LIMIT {:limit}
 ) SELECT live_head, floor, COALESCE(window.seq,0), COALESCE(window.collection,''), COALESCE(window.record_id,''),
 COALESCE(window.op,''), COALESCE(window.data,''), COALESCE(window.at,0), COALESCE(window.origin,''), COALESCE(window.schema,'')`
	withBefore := hasBefore(app)
	if withBefore {
		q += `, COALESCE(window.old_data,'')`
	}
	q += `
 FROM bounds LEFT JOIN window ON true ORDER BY window.seq`
	rows, err := app.ConcurrentDB().NewQuery(q).Bind(args).Rows()
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	changes := []Change{}
	var head int64
	for rows.Next() {
		var floor int64
		var ch Change
		dest := []any{&head, &floor, &ch.Seq, &ch.CollectionID, &ch.RecordID, &ch.Op, &ch.Data, &ch.At, &ch.Origin, &ch.Schema}
		if withBefore {
			dest = append(dest, &ch.Before)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, 0, err
		}
		if after < floor {
			return nil, head, ErrCursorExpired
		}
		if after > head || until > head {
			return nil, head, ErrCursorAhead
		}
		if ch.Seq != 0 {
			changes = append(changes, ch)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if until != 0 {
		head = until
	}
	return changes, head, nil
}

// Head returns the last assigned sequence number.
func Head(app core.App) (int64, error) {
	var seq int64
	err := app.DB().NewQuery("SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name='_nb_changes'),0)").Row(&seq)
	return seq, err
}

// Pruned returns the last sequence number removed by retention. A cursor lower
// than it has missed changes and must take a fresh snapshot.
func Pruned(app core.App) (int64, error) {
	var seq int64
	err := app.DB().NewQuery("SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='pruned'").Row(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return seq, err
}

// Prune removes changes older than before that every registered consumer read.
func Prune(app core.App, before time.Time) error {
	return app.RunInTransaction(func(tx core.App) error {
		var upto int64
		err := tx.DB().NewQuery(`SELECT COALESCE(MAX(seq),0) FROM _nb_changes WHERE seq < COALESCE(
            (SELECT seq FROM _nb_changes WHERE at >= {:t} ORDER BY seq LIMIT 1), 9223372036854775807)
            AND seq<=COALESCE((SELECT MIN(seq) FROM _nb_cdc_cursors), 9223372036854775807)`).
			Bind(dbx.Params{"t": before.UnixMilli()}).Row(&upto)
		if err != nil || upto == 0 {
			return err
		}
		if _, err := tx.DB().NewQuery("DELETE FROM _nb_changes WHERE seq<={:s}").Bind(dbx.Params{"s": upto}).Execute(); err != nil {
			return err
		}
		_, err = tx.DB().NewQuery("INSERT INTO _nb_cdc_state(key,value) VALUES('pruned',{:s}) ON CONFLICT(key) DO UPDATE SET value=excluded.value").
			Bind(dbx.Params{"s": strconv.FormatInt(upto, 10)}).Execute()
		return err
	})
}

func (p *plugin) schedulePrune() {
	job := func() {
		if err := Prune(p.app, time.Now().Add(-p.retention)); err != nil {
			p.app.Logger().Warn("cdc: retention cleanup failed", "error", err)
		}
	}
	// An external SQLite process cannot notify the quiet scheduler. An
	// opted-in log needs this hourly check even while NovaBase itself is idle.
	p.app.Cron().MustAdd("__nbChangesRetention__", "17 * * * *", job)
}

func (p *plugin) wake() {
	p.mu.Lock()
	close(p.changed)
	p.changed = make(chan struct{})
	p.mu.Unlock()
}

// Changed returns a channel closed after the next record write through the app.
// Raw SQL writes don't signal it, so waiters must also poll on a timer.
func Changed(app core.App) <-chan struct{} {
	p := instance(app)
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.changed
}

// Consume hands the changes after the saved cursor of name to fn and advances
// the cursor in the same transaction, so effects written to this database happen
// exactly once. It returns the number of changes processed.
func Consume(app core.App, name string, limit int, fn func(tx core.App, changes []Change) error) (int, error) {
	n := 0
	err := app.RunInTransaction(func(tx core.App) error {
		var after int64
		err := tx.DB().NewQuery("SELECT seq FROM _nb_cdc_cursors WHERE name={:n}").Bind(dbx.Params{"n": name}).Row(&after)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		changes, _, err := ReadPage(tx, after, 0, limit, "")
		if err != nil || len(changes) == 0 {
			return err
		}
		if err := fn(tx, changes); err != nil {
			return err
		}
		n = len(changes)
		_, err = tx.DB().NewQuery("INSERT INTO _nb_cdc_cursors(name,seq) VALUES({:n},{:s}) ON CONFLICT(name) DO UPDATE SET seq=excluded.seq").
			Bind(dbx.Params{"n": name, "s": changes[len(changes)-1].Seq}).Execute()
		return err
	})
	return n, err
}

type item struct {
	Seq          int64          `json:"seq"`
	Collection   string         `json:"collection"`
	CollectionID string         `json:"collectionId"`
	RecordID     string         `json:"recordId"`
	Op           string         `json:"op"`
	Data         map[string]any `json:"data,omitempty"`
	At           int64          `json:"at"`
	Origin       string         `json:"origin,omitempty"`
	Schema       string         `json:"schema"`
	Before       map[string]any `json:"before,omitempty"`
}

func (p *plugin) list(e *core.RequestEvent) error {
	if !Enabled(e.App) {
		return e.NotFoundError("Change data capture is not enabled.", nil)
	}
	query := e.Request.URL.Query()
	after, err := parseInt(query.Get("after"), 0)
	if err != nil {
		return e.BadRequestError("Invalid cursor.", nil)
	}
	limit, err := parseInt(query.Get("limit"), 100)
	if err != nil || limit < 1 || limit > maxLimit {
		return e.BadRequestError("limit must be 1-1000.", nil)
	}
	wait, err := parseInt(query.Get("wait"), 0)
	if err != nil || wait > maxWaitSeconds {
		return e.BadRequestError("wait must be 0-30 seconds.", nil)
	}
	collectionID := ""
	if name := query.Get("collection"); name != "" {
		c, err := e.App.FindCachedCollectionByNameOrId(name)
		if err != nil {
			return e.NotFoundError("Missing collection.", nil)
		}
		collectionID = c.Id
	}
	until, err := parseInt(query.Get("until"), 0)
	if err != nil {
		return e.BadRequestError("Invalid upper bound.", nil)
	}

	ctx, cancel := context.WithTimeout(e.Request.Context(), time.Duration(wait)*time.Second)
	defer cancel()
	var changes []Change
	var head int64
	for {
		signal := Changed(e.App) // taken before reading so no write is missed
		changes, head, err = ReadPage(e.App, after, until, int(limit), collectionID)
		if errors.Is(err, ErrCursorExpired) || errors.Is(err, ErrCursorAhead) {
			return e.Error(http.StatusGone, "The cursor is outside the retained log. Take a new snapshot.", nil)
		}
		if err != nil {
			return err
		}
		if len(changes) > 0 || wait == 0 || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-signal:
		case <-time.After(time.Second):
		}
	}

	items := make([]item, 0, len(changes))
	cursor := after
	for _, ch := range changes {
		it := item{Seq: ch.Seq, CollectionID: ch.CollectionID, RecordID: ch.RecordID, Op: ch.Op, At: ch.At, Origin: ch.Origin, Schema: ch.Schema}
		if c, err := e.App.FindCachedCollectionByNameOrId(ch.CollectionID); err == nil {
			it.Collection = c.Name
		}
		if ch.Data != "" {
			if it.Data, err = ch.Values(); err != nil {
				return err
			}
			// credentials never leave through the feed
			delete(it.Data, core.FieldNamePassword)
			delete(it.Data, core.FieldNameTokenKey)
		}
		if ch.Before != "" {
			if it.Before, err = ch.BeforeValues(); err != nil {
				return err
			}
			delete(it.Before, core.FieldNamePassword)
			delete(it.Before, core.FieldNameTokenKey)
		}
		items = append(items, it)
		cursor = ch.Seq
	}
	// with a collection filter and nothing left, move past unrelated changes
	if collectionID != "" && len(changes) < int(limit) && head > cursor {
		cursor = head
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items, "cursor": cursor, "head": head})
}

func parseInt(s string, def int64) (int64, error) {
	if s == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err == nil && n < 0 {
		err = errors.New("negative")
	}
	return n, err
}
