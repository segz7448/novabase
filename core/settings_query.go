package core

import (
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/tools/security"
	"github.com/segz7448/novabase/tools/types"
)

type Param struct {
	BaseModel

	Created types.DateTime `db:"created" json:"created"`
	Updated types.DateTime `db:"updated" json:"updated"`
	Value   types.JSONRaw  `db:"value" json:"value"`
}

func (m *Param) TableName() string {
	return paramsTable
}

// ReloadSettings initializes and reloads the stored application settings.
//
// If no settings were stored it will persist the current app ones.
func (app *BaseApp) ReloadSettings() error {
	param := &Param{}
	err := app.ModelQuery(param).Model(paramsKeySettings, param)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	// no settings were previously stored -> save
	// (ReloadSettings() will be invoked again by a system hook after successful save)
	if param.Id == "" {
		// force insert in case the param entry was deleted manually after application start
		app.Settings().MarkAsNew()
		return app.Save(app.Settings())
	}

	event := new(SettingsReloadEvent)
	event.App = app

	return app.OnSettingsReload().Trigger(event, func(e *SettingsReloadEvent) error {
		return e.App.Settings().loadParam(e.App, param)
	})
}

var ErrSettingsEncryptionKeyRequired = errors.New("settings credentials require encryption")

// settingsEncryptionEnv retains explicit --encryptionEnv settings and uses a
// named environment variable by default. Its value never comes from SQLite.
func settingsEncryptionEnv(app App) string {
	if name := app.EncryptionEnv(); name != "" {
		return name
	}
	return "NB_SETTINGS_KEY"
}

// loadParam loads settings and reseals a legacy plaintext row once a key has
// been configured. It never serves stored plaintext credentials without a key.
func (s *Settings) loadParam(app App, param *Param) error {
	keyEnv := settingsEncryptionEnv(app)
	key := os.Getenv(keyEnv)
	decoded := newDefaultSettings().settings
	if err := json.Unmarshal(param.Value, &decoded); err != nil {
		if key == "" {
			return fmt.Errorf("invalid settings db data or missing encryption key %q", keyEnv)
		}
		decrypted, err := security.Decrypt(string(param.Value), key)
		if err != nil {
			return errors.New("could not authenticate stored settings")
		}
		if err := json.Unmarshal(decrypted, &decoded); err != nil {
			return err
		}
	} else {
		if key == "" && (decoded.SMTP.Password != "" || decoded.S3.Secret != "" || decoded.Backups.S3.Secret != "") {
			return fmt.Errorf("set %s before starting with stored settings credentials", keyEnv)
		}
		if key != "" {
			sealed, err := security.Encrypt(param.Value, key)
			if err != nil {
				return fmt.Errorf("could not seal settings with %s: %w", keyEnv, err)
			}
			// Keep the old row if anything fails and avoid replacing newer settings.
			operation, err := app.DB().NewQuery("UPDATE _params SET value={:sealed} WHERE id={:id} AND CAST(value AS TEXT)={:old}").
				Bind(dbx.Params{"id": param.Id, "sealed": sealed, "old": string(param.Value)}).Execute()
			if err != nil {
				return err
			}
			count, err := operation.RowsAffected()
			if err != nil {
				return err
			}
			if count != 1 {
				return errors.New("settings changed during encryption; reload required")
			}
		}
	}
	s.mu.Lock()
	s.settings = decoded
	s.mu.Unlock()
	return s.PostScan()
}
