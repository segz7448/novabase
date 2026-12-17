package apis

import (
	"time"

	"github.com/segz7448/novabase/core"
)

func queueRecordMail(app core.App, rec *core.Record, kind core.AuthMailKind, cooldownKey string, send func(core.App, *core.Record) error) {
	collection, id, address, key := rec.Collection().Id, rec.Id, rec.Email(), rec.TokenKey()
	core.QueueAuthMailAfterCommit(app, kind, func(root core.App) bool {
		if cooldownKey != "" {
			accepted := false
			root.Store().GetOrSet(cooldownKey, func() any { accepted = true; return struct{}{} })
			if !accepted {
				return false
			}
			time.AfterFunc(2*time.Minute, func() { root.Store().Remove(cooldownKey) })
		}
		return true
	}, func(root core.App) error {
		latest, err := root.FindRecordById(collection, id)
		if err != nil {
			return err
		}
		if latest.Email() != address || latest.TokenKey() != key || kind == core.VerificationMail && latest.Verified() {
			return nil
		}
		return send(root, latest)
	})
}
