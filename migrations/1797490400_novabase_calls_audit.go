package migrations

import "github.com/segz7448/novabase/core"

func init() {
	core.SystemMigrations.Register(func(tx core.App) error {
		_, err := tx.DB().NewQuery(`CREATE TABLE _nova_calls_audit (
			seq INTEGER PRIMARY KEY AUTOINCREMENT,
			at INTEGER NOT NULL,
			kind TEXT NOT NULL,
			node TEXT NOT NULL DEFAULT '',
			generation INTEGER NOT NULL DEFAULT 0,
			accepted INTEGER NOT NULL DEFAULT 0,
			rejected INTEGER NOT NULL DEFAULT 0,
			limited INTEGER NOT NULL DEFAULT 0,
			relayed_bytes INTEGER NOT NULL DEFAULT 0
		);
		CREATE INDEX _nova_calls_audit_time ON _nova_calls_audit(at);`).Execute()
		return err
	}, func(tx core.App) error {
		_, err := tx.DB().NewQuery(`DROP TABLE IF EXISTS _nova_calls_audit`).Execute()
		return err
	})
}
