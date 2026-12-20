package migrations

import "github.com/segz7448/novabase/core"

func init() {
	core.SystemMigrations.Register(func(tx core.App) error {
		_, err := tx.DB().NewQuery(`CREATE TABLE _nova_personal_calls (
			id TEXT PRIMARY KEY NOT NULL,
			caller TEXT NOT NULL, callee TEXT NOT NULL,
			caller_device TEXT NOT NULL, answer_device TEXT NOT NULL DEFAULT '',
			mode TEXT NOT NULL CHECK(mode IN ('voice','video')),
			state TEXT NOT NULL CHECK(state IN ('pending','ringing','answered','ended')),
			reason TEXT NOT NULL DEFAULT '',
			created INTEGER NOT NULL, deadline INTEGER NOT NULL,
			ringing_at INTEGER NOT NULL DEFAULT 0, answered_at INTEGER NOT NULL DEFAULT 0, ended_at INTEGER NOT NULL DEFAULT 0,
			CHECK(caller<>callee)
		) WITHOUT ROWID;
		CREATE INDEX _nova_personal_caller ON _nova_personal_calls(caller,created DESC);
		CREATE INDEX _nova_personal_callee ON _nova_personal_calls(callee,created DESC);
		CREATE INDEX _nova_personal_deadline ON _nova_personal_calls(deadline) WHERE state<>'ended';
		CREATE INDEX _nova_personal_history ON _nova_personal_calls(ended_at) WHERE state='ended';
		CREATE TRIGGER _nova_personal_room_cleanup AFTER DELETE ON _nova_personal_calls
		BEGIN DELETE FROM _nova_call_rooms WHERE id=('p-' || OLD.id); END;`).Execute()
		return err
	}, func(tx core.App) error {
		_, err := tx.DB().NewQuery(`DELETE FROM _nova_call_rooms WHERE id IN (SELECT 'p-' || id FROM _nova_personal_calls);
			DROP TABLE IF EXISTS _nova_personal_calls;`).Execute()
		return err
	})
}
