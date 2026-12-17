package migrations

import "github.com/segz7448/novabase/core"

func init() {
	core.SystemMigrations.Register(func(tx core.App) error {
		_, err := tx.DB().NewQuery(`CREATE TABLE _nova_call_rooms (
			id TEXT PRIMARY KEY NOT NULL,
			name TEXT NOT NULL,
			members TEXT NOT NULL CHECK (json_valid(members) AND json_type(members) = 'array')
		) WITHOUT ROWID`).Execute()
		return err
	}, func(tx core.App) error {
		_, err := tx.DB().NewQuery("DROP TABLE IF EXISTS _nova_call_rooms").Execute()
		return err
	})
}
