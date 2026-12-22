package core

import (
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/quiet"
)

const quietKey = "novabase.quiet.profile"

type QuietProfile struct {
	Scheduler *quiet.Scheduler
	LogLevel  slog.Level
	LogDays   int
	LogIP     bool
	LogBatch  int
	LogDelay  time.Duration
}

// EnableQuiet configures an opt-in process profile, independently of persisted settings.
// Call it before registering plugins, bootstrapping, or starting a server.
func EnableQuiet(app App, getenv func(string) string) error {
	switch enabled := getenv("NOVABASE_QUIET"); enabled {
	case "", "0":
		return nil
	case "1":
	default:
		return fmt.Errorf("NOVABASE_QUIET must be 0 or 1")
	}
	q := &QuietProfile{LogLevel: slog.LevelWarn, LogDays: -1, LogBatch: 200, LogDelay: 5 * time.Second}
	if raw := getenv("NOVABASE_QUIET_LOG_LEVEL"); raw != "" {
		if err := q.LogLevel.UnmarshalText([]byte(raw)); err != nil {
			return fmt.Errorf("NOVABASE_QUIET_LOG_LEVEL: invalid slog level")
		}
	}
	for _, opt := range []struct {
		name     string
		p        *int
		min, max int
	}{
		{"NOVABASE_QUIET_LOG_RETENTION_DAYS", &q.LogDays, 0, 365},
		{"NOVABASE_QUIET_LOG_BATCH_SIZE", &q.LogBatch, 1, 1000},
	} {
		if raw := getenv(opt.name); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < opt.min || n > opt.max {
				return fmt.Errorf("%s must be an integer from %d to %d", opt.name, opt.min, opt.max)
			}
			*opt.p = n
		}
	}
	switch raw := getenv("NOVABASE_QUIET_LOG_IP"); raw {
	case "", "0":
	case "1":
		q.LogIP = true
	default:
		return fmt.Errorf("NOVABASE_QUIET_LOG_IP must be 0 or 1")
	}
	if raw := getenv("NOVABASE_QUIET_LOG_BATCH_DELAY"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < time.Second || d > time.Minute {
			return fmt.Errorf("NOVABASE_QUIET_LOG_BATCH_DELAY must be between 1s and 1m")
		}
		q.LogDelay = d
	}
	q.Scheduler = quiet.New()
	app.Store().Set(quietKey, q)
	app.Cron().UseQuiet(q.Scheduler)
	app.Cron().Remove("__pbDBOptimize__")
	for _, session := range []struct {
		id, table string
		purge     func() error
	}{
		{"__pbMFACleanup__", CollectionNameMFAs, app.DeleteExpiredMFAs},
		{"__pbOTPCleanup__", CollectionNameOTPs, app.DeleteExpiredOTPs},
	} {
		app.Cron().Remove(session.id)
		wake := QuietDataCron(app, false, session.id, "0 * * * *", "SELECT EXISTS(SELECT 1 FROM "+session.table+")", func() {
			if err := session.purge(); err != nil {
				app.Logger().Warn("Failed to clean expired auth sessions", "error", err)
			}
		})
		app.OnModelAfterCreateSuccess(session.table).BindFunc(func(e *ModelEvent) error { wake(); return e.Next() })
	}

	// Let plugin-specific shutdown hooks cancel network work before waiting for
	// scheduler callbacks, but stop maintenance before DB handles are closed.
	app.OnTerminate().Bind(&hook.Handler[*TerminateEvent]{Priority: 900, Func: func(e *TerminateEvent) error {
		app.Cron().Stop()
		q.Scheduler.Close()
		return e.Next()
	}})
	return nil
}

func Quiet(app App) *QuietProfile {
	q, _ := app.Store().Get(quietKey).(*QuietProfile)
	return q
}

func RuntimeLogDays(app App) int {
	if q := Quiet(app); q != nil && q.LogDays >= 0 {
		return q.LogDays
	}
	return app.Settings().LogSettings().MaxDays
}

// QuietCron registers normally in the default profile. In quiet mode, it
// arms only when a startup probe or a known work/configuration change finds
// an active job. Call the returned function after the triggering change commits.
// Probe failures keep maintenance enabled rather than silently losing work.
func QuietCron(app App, id, expr string, active func() (bool, error), job func()) func() {
	q := Quiet(app)
	if q == nil {
		app.Cron().MustAdd(id, expr, job)
		return func() {}
	}
	var mu sync.Mutex
	registered := false
	var check func()
	guardedJob := func() { job(); check() }
	check = func() {
		mu.Lock()
		defer mu.Unlock()
		if !app.IsBootstrapped() {
			return
		}
		enabled, err := active()
		enabled = enabled || err != nil
		if enabled == registered {
			return
		}
		if enabled {
			app.Cron().MustAdd(id, expr, guardedJob)
		} else {
			app.Cron().Remove(id)
		}
		registered = enabled
	}
	app.OnServe().BindFunc(func(e *ServeEvent) error { check(); return e.Next() })
	return func() { q.Scheduler.Request("cron.gate."+id, time.Time{}, check) }
}

// QuietDataCron avoids recurring empty cleanup queries; query returns a single
// SQLite boolean describing whether the associated maintenance has work.
func QuietDataCron(app App, aux bool, id, expr, query string, job func()) func() {
	return QuietCron(app, id, expr, func() (bool, error) {
		db := app.DB()
		if aux {
			db = app.AuxDB()
		}
		var n int
		err := db.NewQuery(query).Row(&n)
		return n != 0, err
	}, job)
}
