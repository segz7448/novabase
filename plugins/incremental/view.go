// Package incremental keeps opted-in grouped counts current in the same
// SQLite transaction as source writes. It adds no work to unconfigured tables.
package incremental

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"github.com/spf13/cobra"
)

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

const registry = "_nb_incremental_views"
const viewLimit = 16

func quoted(s string) string    { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func prefix(name string) string { return "_nb_iv_" + name }

type Group struct {
	Key   *string `json:"key"`
	Count int64   `json:"count"`
}

type Spec struct {
	Name       string `json:"name" db:"name"`
	Collection string `json:"collectionId" db:"collection_id"`
	Field      string `json:"groupBy" db:"group_field"`
}

func Register(app core.App, root *cobra.Command) {
	app.OnCollectionUpdateExecute().BindFunc(func(e *core.CollectionEvent) error {
		if err := keepViewSources(e.App, e.Collection); err != nil {
			return err
		}
		return e.Next()
	})
	app.OnCollectionDeleteExecute().BindFunc(func(e *core.CollectionEvent) error {
		if err := ensureNoViews(e.App, e.Collection); err != nil {
			return err
		}
		return e.Next()
	})
	cmd := &cobra.Command{Use: "materialized", Short: "Maintain local incremental aggregate views"}
	cmd.AddCommand(&cobra.Command{Use: "create NAME COLLECTION FIELD", Short: "Create an incrementally maintained grouped count", Args: cobra.ExactArgs(3), RunE: func(cmd *cobra.Command, args []string) error {
		v, err := Create(cmd.Context(), app, args[0], args[1], args[2])
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(v)
	}})
	cmd.AddCommand(&cobra.Command{Use: "read NAME", Short: "Read the first 1000 groups from a materialized view", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		v, err := Read(cmd.Context(), app, args[0])
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(v)
	}})
	cmd.AddCommand(&cobra.Command{Use: "drop NAME", Short: "Remove one materialized view and its triggers", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		return Drop(cmd.Context(), app, args[0])
	}})
	root.AddCommand(cmd)
}

func ensureNoViews(app core.App, col *core.Collection) error {
	if !app.HasTable(registry) {
		return nil
	}
	var active int
	if err := app.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM _nb_incremental_views WHERE collection_id={:c})`).Bind(dbx.Params{"c": col.Id}).Row(&active); err != nil {
		return err
	}
	if active != 0 {
		return errors.New("drop this collection's materialized views before editing its schema or deleting it")
	}
	return nil
}

// keepViewSources allows rule, index and unrelated field edits, and refuses
// only changes that would move what a view's triggers read.
func keepViewSources(app core.App, next *core.Collection) error {
	if !app.HasTable(registry) {
		return nil
	}
	var rows []struct {
		Field string `db:"group_field"`
	}
	if err := app.DB().NewQuery(`SELECT group_field FROM _nb_incremental_views WHERE collection_id={:c}`).Bind(dbx.Params{"c": next.Id}).All(&rows); err != nil || len(rows) == 0 {
		return err
	}
	old, err := app.FindCollectionByNameOrId(next.Id)
	if err != nil {
		return err
	}
	for _, r := range rows {
		a, b := old.Fields.GetByName(r.Field), next.Fields.GetByName(r.Field)
		if old.Name != next.Name || a == nil || b == nil || a.GetId() != b.GetId() || a.Type() != b.Type() || a.ColumnType(app) != b.ColumnType(app) {
			return errors.New("drop this collection's materialized views before renaming it or changing a group field")
		}
	}
	return nil
}

func Create(ctx context.Context, app core.App, name, collection, field string) (out Spec, err error) {
	if !namePattern.MatchString(name) {
		return out, errors.New("view name must be 1 to 40 lowercase letters, digits or underscores, and start with a letter")
	}
	err = app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_incremental_views(name TEXT PRIMARY KEY,collection_id TEXT NOT NULL,group_field TEXT NOT NULL) STRICT`).WithContext(ctx).Execute(); err != nil {
			return err
		}
		col, err := tx.FindCollectionByNameOrId(collection)
		if err != nil {
			return err
		}
		if !col.IsBase() || col.System {
			return errors.New("materialized counts require a non-system base collection")
		}
		f, ok := col.Fields.GetByName(field).(*core.TextField)
		if !ok || f.GetHidden() || field == "id" {
			return errors.New("group on a visible text field other than id")
		}
		protected, err := fieldcrypt.StoredProtection(tx, col.Name, f.GetName())
		if err != nil {
			return err
		}
		if protected {
			return errors.New("protected fields cannot be copied into a materialized view")
		}
		out = Spec{name, col.Id, f.GetName()}
		// Acquire SQLite's writer lock before reading the backfill and publishing
		// triggers. Neither a concurrent write nor a failed DDL step can leave
		// a half-installed view or a gap in the count.
		r, err := tx.DB().NewQuery(`INSERT INTO _nb_incremental_views(name,collection_id,group_field)
			SELECT {:n},{:c},{:f} WHERE (SELECT count(*) FROM _nb_incremental_views)<{:max}`).Bind(dbx.Params{"n": name, "c": col.Id, "f": f.GetName(), "max": viewLimit}).WithContext(ctx).Execute()
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return errors.New("materialized view limit reached")
		}
		for _, stmt := range definition(name, col.Name, f.GetName()) {
			if _, err := tx.DB().NewQuery(stmt).WithContext(ctx).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func definition(name, collection, field string) []string {
	base := prefix(name)
	view, table, col := quoted(base), quoted(collection), quoted(field)
	key := func(v string) string { return "coalesce(CAST(" + v + " AS TEXT),'') COLLATE BINARY" }
	nilKey := func(v string) string { return "(" + v + " IS NULL)" }
	old, newValue := "OLD."+col, "NEW."+col
	add := fmt.Sprintf(`INSERT INTO %s (null_key,group_key,n) VALUES (%s,%s,1) ON CONFLICT(null_key,group_key) DO UPDATE SET n=n+1;`, view, nilKey(newValue), key(newValue))
	match := fmt.Sprintf(`null_key=%s AND group_key=(%s)`, nilKey(old), key(old))
	remove := fmt.Sprintf(`DELETE FROM %s WHERE %s AND n=1; UPDATE %s SET n=n-1 WHERE %s;`, view, match, view, match)
	return []string{
		fmt.Sprintf(`CREATE TABLE %s (null_key INTEGER NOT NULL,group_key TEXT NOT NULL,n INTEGER NOT NULL CHECK(n>0),PRIMARY KEY(null_key,group_key)) STRICT, WITHOUT ROWID`, view),
		fmt.Sprintf(`INSERT INTO %s SELECT %s,%s,count(*) FROM %s GROUP BY 1,2`, view, nilKey(col), key(col), table),
		fmt.Sprintf(`CREATE TRIGGER %s AFTER INSERT ON %s BEGIN %s END`, quoted(base+"_insert"), table, add),
		fmt.Sprintf(`CREATE TRIGGER %s AFTER DELETE ON %s BEGIN %s END`, quoted(base+"_delete"), table, remove),
		fmt.Sprintf(`CREATE TRIGGER %s AFTER UPDATE OF %s ON %s WHEN %s COLLATE BINARY IS NOT %s COLLATE BINARY BEGIN %s %s END`, quoted(base+"_update"), col, table, old, newValue, remove, add),
	}
}

func Read(ctx context.Context, app core.App, name string) ([]Group, error) {
	if !namePattern.MatchString(name) {
		return nil, errors.New("invalid view name")
	}
	base := prefix(name)
	pool, ok := app.ConcurrentDB().(*dbx.DB)
	if !ok {
		return nil, errors.New("read materialized views outside a write transaction")
	}
	groups := make([]Group, 0)
	err := pool.TransactionalContext(ctx, &sql.TxOptions{ReadOnly: true}, func(tx *dbx.Tx) error {
		var exists int
		if err := tx.NewQuery(`SELECT count(*) FROM sqlite_schema WHERE name={:name} AND type='table'`).Bind(dbx.Params{"name": registry}).Row(&exists); err != nil || exists != 1 {
			return errors.New("no materialized view with that name")
		}
		var active int
		err := tx.NewQuery(`SELECT count(*) FROM _nb_incremental_views v JOIN _collections c ON v.collection_id=c.id
			JOIN sqlite_schema s ON s.tbl_name=c.name AND s.type='trigger' AND s.name IN ({:ins},{:upd},{:del}) WHERE v.name={:n}`).
			Bind(dbx.Params{"n": name, "ins": base + "_insert", "upd": base + "_update", "del": base + "_delete"}).Row(&active)
		if err != nil {
			return err
		}
		if active != 3 {
			return errors.New("view missing or its source changed; recreate it before reading")
		}
		rows, err := tx.NewQuery("SELECT CASE null_key WHEN 0 THEN group_key END,n FROM " + quoted(base) + " ORDER BY null_key,group_key LIMIT 1001").Rows()
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var g Group
			if err = rows.Scan(&g.Key, &g.Count); err != nil {
				return err
			}
			groups = append(groups, g)
		}
		if len(groups) > 1000 {
			return errors.New("view has more than 1000 groups; query the backing table with a narrower SQL range")
		}
		return rows.Err()
	})
	return groups, err
}

func Drop(ctx context.Context, app core.App, name string) error {
	if !namePattern.MatchString(name) {
		return errors.New("invalid view name")
	}
	base := prefix(name)
	return app.RunInTransaction(func(tx core.App) error {
		r, err := tx.DB().NewQuery(`DELETE FROM _nb_incremental_views WHERE name={:n}`).Bind(dbx.Params{"n": name}).WithContext(ctx).Execute()
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return errors.New("no materialized view with that name")
		}
		for _, suffix := range []string{"_insert", "_update", "_delete"} {
			if _, err = tx.DB().NewQuery("DROP TRIGGER IF EXISTS " + quoted(base+suffix)).WithContext(ctx).Execute(); err != nil {
				return err
			}
		}
		_, err = tx.DB().NewQuery("DROP TABLE IF EXISTS " + quoted(base)).WithContext(ctx).Execute()
		return err
	})
}
