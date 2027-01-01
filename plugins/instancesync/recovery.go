package instancesync

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/sqlitereplica"
)

// RecoverySnapshot writes a new point-in-time data.db copy with replication
// state removed. It never changes the source, overwrites a destination, or
// replaces either live database. The operator must preserve both originals
// and reconcile unacknowledged edits before selecting a new common baseline.
func RecoverySnapshot(ctx context.Context, app core.App, dest string) error {
	if app.TxInfo() != nil {
		return errors.New("recovery snapshot must run outside a transaction")
	}
	abs, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return err
	}
	dest = filepath.Join(parent, filepath.Base(abs))
	if _, err := os.Lstat(dest); err == nil || !errors.Is(err, os.ErrNotExist) {
		return errors.New("choose a new recovery snapshot path")
	}
	work, err := os.MkdirTemp(parent, ".nb-instance-recovery-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	copy, err := sqlitereplica.Snapshot(ctx, app, filepath.Join(work, "detached.sqlite"))
	if err != nil {
		return err
	}
	if err := os.Chmod(copy, 0600); err != nil {
		return err
	}
	if err := detach(ctx, copy); err != nil {
		return err
	}
	if err := sqlitereplica.Verify(ctx, copy); err != nil {
		return err
	}
	f, err := os.Open(copy)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Link(copy, dest); err != nil {
		return err
	}
	return nil
}

func detach(ctx context.Context, path string) error {
	uri := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=rw&_pragma=journal_mode(DELETE)&_pragma=synchronous(FULL)&_pragma=secure_delete(ON)"}).String()
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const defs = `DROP TABLE IF EXISTS _nb_instance_outbox;
 DROP TABLE IF EXISTS _nb_instance_delivery;
 DROP TABLE IF EXISTS _nb_instance_members;
 DROP TABLE IF EXISTS _nb_instance_inbox;
 DROP TABLE IF EXISTS _nb_instance_versions;
 DROP TABLE IF EXISTS _nb_instance_scope;
 DROP TABLE IF EXISTS _nb_instance_files;`
	if _, err := tx.ExecContext(ctx, defs); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='_nb_cdc_state'`).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM _nb_cdc_state WHERE key IN('instance-manifest','instance-outbox-head','instance-failover-feed','instance-failover-durable','instance-failover-sent','instance-failover-joining','instance-voter-id');
  DELETE FROM _nb_cdc_cursors WHERE name='turbo-x100.instance-sync';`); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return db.Close()
}
