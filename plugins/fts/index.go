package fts

import (
	"fmt"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

const triggerSuffix = "_txfts1_"

var operations = []string{"insert", "update", "delete"}

func dropTriggers(app core.App, c *core.Collection) error {
	for _, op := range operations {
		if _, err := app.DB().NewQuery("DROP TRIGGER IF EXISTS " + quote(tableFor(c)+triggerSuffix+op)).Execute(); err != nil {
			return err
		}
	}
	return nil
}

func dropIndex(app core.App, c *core.Collection) error {
	if err := dropTriggers(app, c); err != nil {
		return err
	}
	for _, t := range []string{tableFor(c), tableFor(c) + "_map", tableFor(c) + "_txfts1"} {
		if _, err := app.DB().NewQuery("DROP TABLE IF EXISTS " + quote(t)).Execute(); err != nil {
			return err
		}
	}
	return nil
}

// The insert trigger is the transactionally installed readiness marker. If
// field protection invalidates an index, it also removes its triggers.
func ready(app core.App, c *core.Collection) bool {
	var n int
	err := app.DB().NewQuery(`SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name={:t}`).Bind(dbx.Params{"t": tableFor(c) + triggerSuffix + "insert"}).Row(&n)
	return err == nil && n == 1
}

func ensureReady(app core.App, c *core.Collection) error {
	if ready(app, c) {
		return nil
	}
	return ensureIndex(app, c)
}

func ensureIndex(app core.App, c *core.Collection) error {
	return app.RunInTransaction(func(tx core.App) error {
		fields, err := searchable(tx, c)
		if err != nil {
			return err
		}
		if ready(tx, c) {
			return nil
		}
		if len(fields) == 0 {
			return dropIndex(tx, c)
		}
		cols, stored, next, changes := make([]string, len(fields)), make([]string, len(fields)), make([]string, len(fields)), make([]string, 0, len(fields)+1)
		changes = append(changes, "NEW.id IS NOT OLD.id")
		for i, f := range fields {
			cols[i] = quote(f)
			stored[i] = "COALESCE(c." + cols[i] + ", '')"
			next[i] = "COALESCE(NEW." + cols[i] + ", '')"
			changes = append(changes, "NEW."+cols[i]+" IS NOT OLD."+cols[i])
		}
		tbl, m, src := quote(tableFor(c)), quote(tableFor(c)+"_map"), quote(c.Name)
		names := strings.Join(cols, ", ")
		namesNext := strings.Join(next, ", ")
		var previous []string
		if err := tx.DB().NewQuery("SELECT name FROM pragma_table_info({:t}) ORDER BY cid").Bind(dbx.Params{"t": tableFor(c)}).Column(&previous); err != nil {
			return err
		}
		compatible := strings.Join(previous, ",") == "record_id,"+strings.Join(fields, ",") && tx.HasTable(tableFor(c)+"_map")
		create := []string{}
		if !compatible {
			if err := dropIndex(tx, c); err != nil {
				return err
			}
			create = append(create,
				"CREATE TABLE "+m+" (rid INTEGER PRIMARY KEY, record_id TEXT NOT NULL UNIQUE)",
				fmt.Sprintf("CREATE VIRTUAL TABLE %s USING fts5(record_id UNINDEXED, %s, tokenize='unicode61 remove_diacritics 2', prefix='2 3')", tbl, names),
			)
		} else {
			// Backfill from authoritative records when upgrading an older index.
			// Schema changes after upgrade only rebuild when the index policy changes.
			var n int
			err := tx.DB().NewQuery(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name={:t}`).Bind(dbx.Params{"t": tableFor(c) + "_txfts1"}).Row(&n)
			if err != nil {
				return err
			}
			compatible = n == 1
		}
		if !compatible {
			create = append(create,
				"DELETE FROM "+tbl, "DELETE FROM "+m,
				"INSERT INTO "+m+"(record_id) SELECT id FROM "+src,
				fmt.Sprintf("INSERT INTO %s(rowid, record_id, %s) SELECT m.rid,c.id,%s FROM %s c JOIN %s m ON m.record_id=c.id", tbl, names, strings.Join(stored, ", "), src, m),
				"CREATE TABLE IF NOT EXISTS "+quote(tableFor(c)+"_txfts1")+"(version INTEGER)",
			)
		}
		del := func(ref string) string {
			return "DELETE FROM " + tbl + " WHERE rowid=(SELECT rid FROM " + m + " WHERE record_id=" + ref + ".id); "
		}
		prune := "DELETE FROM " + m + " WHERE record_id=OLD.id; "
		insert := "INSERT INTO " + m + "(record_id) VALUES(NEW.id) ON CONFLICT(record_id) DO NOTHING; " + del("NEW") + fmt.Sprintf("INSERT INTO %s(rowid,record_id,%s) SELECT rid,NEW.id,%s FROM %s WHERE record_id=NEW.id; ", tbl, names, namesNext, m)
		body := []string{insert, "DELETE FROM " + tbl + " WHERE OLD.id IS NOT NEW.id AND rowid=(SELECT rid FROM " + m + " WHERE record_id=OLD.id); DELETE FROM " + m + " WHERE record_id=OLD.id AND OLD.id IS NOT NEW.id; " + insert, del("OLD") + prune}
		for i, op := range operations {
			when := ""
			if op == "update" {
				when = " WHEN " + strings.Join(changes, " OR ")
			}
			create = append(create, "CREATE TRIGGER "+quote(tableFor(c)+triggerSuffix+op)+" AFTER "+strings.ToUpper(op)+" ON "+src+when+" BEGIN "+body[i]+"END")
		}
		for _, q := range create {
			if _, err := tx.DB().NewQuery(q).Execute(); err != nil {
				return fmt.Errorf("update FTS index: %w", err)
			}
		}
		return nil
	})
}
