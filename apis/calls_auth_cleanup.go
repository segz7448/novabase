package apis

import (
	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
)

// Delete invitation keys with their account or auth collection, so recreating
// a record with the former ID cannot inherit access to a private room.
func bindCallAccountDeletion(app core.App) {
	const id = "novabase.calls.accountDeletion"
	app.OnRecordDelete().Bind(&hook.Handler[*core.RecordEvent]{Id: id, Func: func(e *core.RecordEvent) error {
		if !e.Record.Collection().IsAuth() {
			return e.Next()
		}
		previous := e.App
		return previous.RunInTransaction(func(tx core.App) error {
			if err := removeCallInvitations(tx, callIdentity(e.Record), ""); err != nil {
				return err
			}
			e.App = tx
			defer func() { e.App = previous }()
			return e.Next()
		})
	}})
	app.OnCollectionDelete().Bind(&hook.Handler[*core.CollectionEvent]{Id: id, Func: func(e *core.CollectionEvent) error {
		if !e.Collection.IsAuth() {
			return e.Next()
		}
		previous := e.App
		return previous.RunInTransaction(func(tx core.App) error {
			if err := removeCallInvitations(tx, "", e.Collection.Id+":"); err != nil {
				return err
			}
			e.App = tx
			defer func() { e.App = previous }()
			return e.Next()
		})
	}})
	app.OnRecordAfterDeleteSuccess().Bind(&hook.Handler[*core.RecordEvent]{Id: id, Func: func(e *core.RecordEvent) error {
		if e.Record.Collection().IsAuth() {
			evictDeletedIdentity(e.App, e.Record.Collection().Id, callIdentity(e.Record))
		}
		return e.Next()
	}})
	app.OnCollectionAfterDeleteSuccess().Bind(&hook.Handler[*core.CollectionEvent]{Id: id, Func: func(e *core.CollectionEvent) error {
		if e.Collection.IsAuth() {
			evictDeletedIdentity(e.App, e.Collection.Id, "")
		}
		return e.Next()
	}})
}

func removeCallInvitations(tx core.App, exact, prefix string) error {
	const identity = `(({:exact} <> '' AND (caller={:exact} OR callee={:exact})) OR ({:prefix} <> '' AND (substr(caller,1,length({:prefix}))={:prefix} OR substr(callee,1,length({:prefix}))={:prefix})))`
	if _, err := tx.DB().Delete("_nova_personal_calls", dbx.NewExp(identity, dbx.Params{"exact": exact, "prefix": prefix})).Execute(); err != nil {
		return err
	}
	const match = `(({:exact} <> '' AND value = {:exact}) OR ({:prefix} <> '' AND substr(value, 1, length({:prefix})) = {:prefix}))`
	_, err := tx.DB().NewQuery(`UPDATE _nova_call_rooms
		SET members=(SELECT json_group_array(value) FROM json_each(_nova_call_rooms.members) WHERE NOT ` + match + `)
		WHERE EXISTS (SELECT 1 FROM json_each(_nova_call_rooms.members) WHERE ` + match + `)`).
		Bind(dbx.Params{"exact": exact, "prefix": prefix}).Execute()
	return err
}

func evictDeletedIdentity(app core.App, collection, owner string) {
	if c, _ := app.Store().Get(callsStoreKey).(*callsController); c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.media.EvictIdentity(collection, owner)
	}
}
