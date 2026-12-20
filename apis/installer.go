package apis

import (
	"database/sql"
	"errors"

	"github.com/fatih/color"
	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

// DefaultInstallerFunc prints local CLI setup guidance. It never creates or logs
// a credential, opens a browser, or exposes a setup URL.
func DefaultInstallerFunc(_ core.App, _ *core.Record, _ string) error {
	color.Magenta("Create the first administrator locally: novabase --dir=YOUR_DATA_DIR superuser create EMAIL")
	return nil
}

func loadInstaller(
	app core.App,
	baseURL string,
	installerFunc func(app core.App, systemSuperuser *core.Record, baseURL string) error,
) error {
	if !needInstallerSuperuser(app) {
		return nil
	}
	if installerFunc == nil {
		return DefaultInstallerFunc(app, nil, "")
	}

	superuser, err := findOrCreateInstallerSuperuser(app)
	if err != nil {
		return err
	}

	return installerFunc(app, superuser, baseURL)
}

func needInstallerSuperuser(app core.App) bool {
	total, err := app.CountRecords(core.CollectionNameSuperusers, dbx.Not(dbx.HashExp{
		"email": core.DefaultInstallerEmail,
	}))

	return err == nil && total == 0
}

func findOrCreateInstallerSuperuser(app core.App) (*core.Record, error) {
	col, err := app.FindCachedCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		return nil, err
	}

	record, err := app.FindAuthRecordByEmail(col, core.DefaultInstallerEmail)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}

		record = core.NewRecord(col)
		record.SetEmail(core.DefaultInstallerEmail)
		record.SetRandomPassword()

		err = app.Save(record)
		if err != nil {
			return nil, err
		}
	}

	return record, nil
}
