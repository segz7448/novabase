package core

import (
	"context"
	"net/http"
)

const startupRecoveryKey = "@novaStartupRecovery"
const migrationRescueKey = "@novaMigrationRescue"

// StartupRecovery is installed by the bundled recovery service. A non-nil
// handler replaces normal serving before application bootstrap runs.
type StartupRecovery interface {
	Prepare(context.Context) (http.Handler, error)
}

func SetStartupRecovery(app App, controller StartupRecovery) {
	app.Store().Set(startupRecoveryKey, controller)
}
func GetStartupRecovery(app App) StartupRecovery {
	controller, _ := app.Store().Get(startupRecoveryKey).(StartupRecovery)
	return controller
}

// SetMigrationRescue installs the pre-migration safety checkpoint. The
// callback is invoked only when the migration runner will change the store.
func SetMigrationRescue(app App, fn func() error) { app.Store().Set(migrationRescueKey, fn) }
func migrationRescue(app App) error {
	if fn, ok := app.Store().Get(migrationRescueKey).(func() error); ok && fn != nil {
		return fn()
	}
	return nil
}
