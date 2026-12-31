package core

import (
	"bytes"
	"database/sql"
	"encoding/base64"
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
var ErrSettingsRecoveryMissingKey = errors.New("the settings encryption key is missing")
var ErrSettingsRecoveryInvalidKey = errors.New("the settings encryption key is not a valid length")
var ErrSettingsRecoveryWrongKey = errors.New("the stored settings did not authenticate with the configured key")
var ErrSettingsRecoveryUnreadable = errors.New("the stored settings are not a readable settings object")

const managedSettingsKey = "@novaManagedSettingsKey"

// SetManagedSettingsKey supplies a locally managed key before bootstrap. It
// affects settings only, not any other subsystem using the legacy environment.
func SetManagedSettingsKey(app App, key string) { app.Store().Set(managedSettingsKey, key) }

func SettingsKey(app App) string {
	if key, ok := app.Store().Get(managedSettingsKey).(string); ok && key != "" {
		return key
	}
	return os.Getenv(settingsEncryptionEnv(app))
}

// InspectStoredSettings authenticates or validates the existing data without
// resealing, returning errors that never include stored settings or a key.
func InspectStoredSettings(raw []byte, key string) error {
	decoded, plain, err := decodeStoredSettings(raw, key)
	if err == nil && plain && key != "" && len(key) != 16 && len(key) != 24 && len(key) != 32 {
		return ErrSettingsRecoveryInvalidKey
	}
	if err == nil && plain && key == "" && (decoded.SMTP.Password != "" || decoded.S3.Secret != "" || decoded.Backups.S3.Secret != "") {
		return ErrSettingsRecoveryMissingKey
	}
	return err
}

func decodeStoredSettings(raw []byte, key string) (settings, bool, error) {
	decoded := newDefaultSettings().settings
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) != 0 && trimmed[0] == '{' {
		if json.Unmarshal(trimmed, &decoded) != nil {
			return decoded, true, ErrSettingsRecoveryUnreadable
		}
		return decoded, true, nil
	}
	blob, err := base64.StdEncoding.DecodeString(string(trimmed))
	if err != nil || len(blob) < 28 {
		return decoded, false, ErrSettingsRecoveryUnreadable
	}
	if key == "" {
		return decoded, false, ErrSettingsRecoveryMissingKey
	}
	plaintext, err := security.Decrypt(string(trimmed), key)
	if err != nil {
		return decoded, false, ErrSettingsRecoveryWrongKey
	}
	plaintext = bytes.TrimSpace(plaintext)
	if len(plaintext) == 0 || plaintext[0] != '{' || json.Unmarshal(plaintext, &decoded) != nil {
		return decoded, false, ErrSettingsRecoveryUnreadable
	}
	return decoded, false, nil
}

// StoredSettingsReadable reports whether the exact settings can be resealed
// with the current key without exposing any cleartext.
func StoredSettingsReadable(raw []byte, key string) bool {
	_, _, err := decodeStoredSettings(raw, key)
	return err == nil
}

// SealRecoverySettings preserves readable settings or seals defaults when the
// owner explicitly confirmed resetting data that cannot be opened. The caller
// is responsible for both owner authorization and snapshot creation.
func SealRecoverySettings(raw []byte, oldKey, newKey string) (ciphertext string, reset bool, err error) {
	decoded, _, decodeErr := decodeStoredSettings(raw, oldKey)
	if decodeErr != nil {
		decoded = newDefaultSettings().settings
		decoded.SuperuserIPs = []string{"127.0.0.1", "::1"}
		decoded.RateLimits.Enabled = true
	}
	value, err := json.Marshal(decoded, json.Deterministic(true))
	if err != nil {
		return "", false, err
	}
	ciphertext, err = security.Encrypt(value, newKey)
	return ciphertext, decodeErr != nil, err
}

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
	key := SettingsKey(app)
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
