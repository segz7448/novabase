package vector

import (
	"errors"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

func pendingName(c conf) string               { return "_nb_vector_pending_" + tableName(c) }
func pendingTable(c conf) string              { return ident(pendingName(c)) }
func pendingTrigger(c conf, op string) string { return pendingName(c) + "_" + strings.ToLower(op) }

// The durable marker is written by SQLite in the same commit as the source
// row. A process may stop before the ordinary index-update hook is called;
// search detects those commits and never reads that incomplete shortlist.
func installPending(app core.App, c conf) error {
	if _, err := app.DB().NewQuery("CREATE TABLE " + pendingTable(c) + "(id TEXT PRIMARY KEY) STRICT, WITHOUT ROWID").Execute(); err != nil {
		return err
	}
	mark := func(id string) string {
		return "INSERT INTO " + pendingTable(c) + "(id) VALUES (" + id + ") ON CONFLICT(id) DO NOTHING;"
	}
	for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
		event, when, body := op, "", ""
		switch op {
		case "INSERT":
			body = mark("NEW.id")
		case "DELETE":
			body = mark("OLD.id")
		case "UPDATE":
			event += " OF id," + ident(c.field)
			when = " WHEN OLD.id IS NOT NEW.id OR OLD." + ident(c.field) + " IS NOT NEW." + ident(c.field)
			body = mark("OLD.id") + mark("NEW.id")
		}
		stmt := "CREATE TRIGGER " + ident(pendingTrigger(c, op)) + " AFTER " + event + " ON " + ident(c.collection) + when + " BEGIN " + body + " END"
		if _, err := app.DB().NewQuery(stmt).Execute(); err != nil {
			return err
		}
	}
	return nil
}

func activePending(app core.App, c conf) (bool, error) {
	if !app.HasTable(pendingName(c)) {
		return false, nil
	}
	var installed int
	err := app.DB().NewQuery(`SELECT count(*) FROM sqlite_schema WHERE type='trigger' AND tbl_name={:c} AND name IN ({:a},{:b},{:d})`).
		Bind(dbx.Params{"c": c.collection, "a": pendingTrigger(c, "INSERT"), "b": pendingTrigger(c, "UPDATE"), "d": pendingTrigger(c, "DELETE")}).Row(&installed)
	return installed == 3, err
}

func drainPending(app core.App, c conf) error {
	for {
		var rows []struct {
			ID string `db:"id"`
		}
		if err := app.DB().NewQuery("SELECT id FROM " + pendingTable(c) + " ORDER BY id LIMIT 256").All(&rows); err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for _, r := range rows {
			if err := syncOne(app, c, r.ID); err != nil {
				return err
			}
		}
	}
}

func refuseAngularSourceEdit(app core.App, col *core.Collection) error {
	if !app.HasTable(ConfigCollection) {
		return nil
	}
	var exists int
	if err := app.DB().NewQuery(`SELECT count(*) FROM pragma_table_info('_nb_vector_fields') WHERE name='index'`).Row(&exists); err != nil || exists == 0 {
		return err
	}
	if err := app.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM _nb_vector_fields WHERE collection={:c} AND "index"={:i})`).
		Bind(dbx.Params{"c": col.Name, "i": angularIndex}).Row(&exists); err != nil {
		return err
	}
	if exists != 0 {
		return errors.New("disable angular indexing before editing or deleting its source collection")
	}
	return nil
}

// keepAngularSources allows rule, index and unrelated field edits, and refuses
// only changes that would move what the pending-change triggers read.
func keepAngularSources(app core.App, next *core.Collection) error {
	if !app.HasTable(ConfigCollection) {
		return nil
	}
	old, err := app.FindCollectionByNameOrId(next.Id)
	if err != nil {
		return err
	}
	configs, err := confs(app, old.Name)
	if err != nil {
		return err
	}
	for _, c := range configs {
		if c.index != angularIndex {
			continue
		}
		a, b := old.Fields.GetByName(c.field), next.Fields.GetByName(c.field)
		if old.Name != next.Name || a == nil || b == nil || a.GetId() != b.GetId() || a.Type() != b.Type() || a.ColumnType(app) != b.ColumnType(app) {
			return errors.New("disable angular indexing before renaming the source collection or changing its vector field")
		}
	}
	return nil
}
