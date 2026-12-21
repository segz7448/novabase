package migrations

import (
	"errors"
	"github.com/segz7448/novabase/core"
)

func init() {
	core.SystemMigrations.Register(func(tx core.App) error {
		_, err := tx.DB().NewQuery(`ALTER TABLE _nova_call_rooms ADD COLUMN require_e2ee INTEGER NOT NULL DEFAULT 0 CHECK (require_e2ee IN (0, 1))`).Execute()
		return err
	}, func(tx core.App) error {
		// A rollback must not silently discard a protected-room policy.
		var protected int
		if err := tx.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM _nova_call_rooms WHERE require_e2ee = 1)`).Row(&protected); err != nil {
			return err
		}
		if protected != 0 {
			return errors.New("protected Calls room policies exist; reverting would remove their protection requirement")
		}
		_, err := tx.DB().NewQuery(`ALTER TABLE _nova_call_rooms DROP COLUMN require_e2ee`).Execute()
		return err
	})
}
