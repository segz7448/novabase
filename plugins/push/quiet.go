package push

import (
	"context"
	"database/sql"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

const quietPushKey = "push.dispatch.wake"

func pushWakeOnCommit(app core.App) {
	if core.Quiet(app) == nil {
		return
	}
	fn, ok := app.Store().Get(quietPushKey).(func())
	if !ok {
		return
	}
	if tx := app.TxInfo(); tx != nil {
		tx.OnComplete(func(err error) error {
			if err == nil {
				fn()
			}
			return nil
		})
	} else {
		fn()
	}
}

func startQuietWorker(app core.App) {
	q := core.Quiet(app)
	ctx, cancel := context.WithCancel(context.Background())
	app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error { cancel(); return e.Next() })
	providers := []string{"web", "fcm", "apns", "unifiedpush", "campaign"}
	dispatch := func(provider string) func() {
		key := "push.dispatch." + provider
		var run func()
		run = func() {
			if ctx.Err() != nil || !app.IsBootstrapped() {
				return
			}
			var next sql.NullInt64
			query := `SELECT MIN(due) FROM ` + delTable + ` WHERE provider={:p} AND job IS NOT NULL AND status IN ('pending','retry','sending')`
			if provider == "campaign" {
				query = `SELECT MIN(schedule) FROM ` + campaignTable + ` WHERE status='scheduled'`
			}
			err := app.DB().NewQuery(query).Bind(dbx.Params{"p": provider}).Row(&next)
			if err != nil {
				q.Scheduler.Request(key, time.Now().Add(time.Second), run)
				return
			}
			if !next.Valid {
				return
			}
			// An active restore hold with a backlog is the only polling case: removing
			// the operator's marker must resume work without touching an empty outbox.
			if dispatchPaused(app) {
				q.Scheduler.Request(key, time.Now().Add(5*time.Second), run)
				return
			}
			due := time.UnixMilli(next.Int64)
			if due.After(time.Now()) {
				q.Scheduler.RequestExact(key, due, run)
				return
			}
			if provider == "campaign" {
				_, err = workCampaign(app)
			} else {
				_, err = workProvider(ctx, app, provider)
			}
			if err != nil {
				app.Logger().Warn("push outbox worker", "error", "storage operation failed")
				q.Scheduler.Request(key, time.Now().Add(time.Second), run)
			} else {
				q.Scheduler.Request(key, time.Time{}, run)
			}
		}
		return func() { q.Scheduler.Request(key, time.Time{}, run) }
	}
	var wakes []func()
	for _, p := range providers {
		wakes = append(wakes, dispatch(p))
	}
	wake := func() {
		for _, fn := range wakes {
			fn()
		}
	}
	app.Store().Set(quietPushKey, wake)
	wake()
}

func wakeRetention(app core.App) {
	if core.Quiet(app) == nil {
		return
	}
	if fn, ok := app.Store().Get("push.quiet.retention").(func()); ok {
		if tx := app.TxInfo(); tx != nil {
			tx.OnComplete(func(err error) error {
				if err == nil {
					fn()
				}
				return nil
			})
		} else {
			fn()
		}
	}
}
