package connectors

import (
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

// KeyEnv names the key kept outside the data directory and its backups.
const KeyEnv = "NB_CONNECTORS_KEY"

var (
	errNotConfigured = errors.New("connector is not configured")
	errKey           = errors.New("set NB_CONNECTORS_KEY to a 64-character hexadecimal key and restart NovaBase")
	errDecrypt       = errors.New("stored connector cannot be opened with the current server key")
)

type vault struct{ aead cipher.AEAD }

func loadVault() (vault, error) {
	raw := os.Getenv(KeyEnv)
	if raw == "" {
		return vault{}, nil
	}
	key, err := hex.DecodeString(raw)
	if err != nil || len(key) != 32 {
		return vault{}, errKey
	}
	block, err := aes.NewCipher(key)
	clear(key)
	if err != nil {
		return vault{}, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	return vault{aead}, err
}

func initStore(app core.App) error {
	_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_connector_config (
  id TEXT NOT NULL PRIMARY KEY,
  payload BLOB NOT NULL,
  updated TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
 ) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS _nb_connector_runtime (name TEXT NOT NULL PRIMARY KEY, value TEXT NOT NULL) WITHOUT ROWID`).Execute()
	return err
}

func associatedData(id string) []byte { return []byte("novabase:connector:v1:" + id) }

func (v vault) save(app core.App, id string, value any) error {
	if v.aead == nil {
		return errKey
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	defer clear(data)
	ciphertext := v.aead.Seal(nil, nil, data, associatedData(id))
	_, err = app.DB().NewQuery(`INSERT INTO _nb_connector_config (id,payload) VALUES ({:id},{:payload})
 ON CONFLICT(id) DO UPDATE SET payload=excluded.payload,updated=CURRENT_TIMESTAMP`).Bind(dbx.Params{"id": id, "payload": ciphertext}).Execute()
	return err
}

func (v vault) read(app core.App, id string, value any) error {
	var row struct {
		Payload []byte `db:"payload"`
	}
	err := app.ConcurrentDB().NewQuery(`SELECT payload FROM _nb_connector_config WHERE id={:id}`).Bind(dbx.Params{"id": id}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return errNotConfigured
	}
	if err != nil {
		return err
	}
	if v.aead == nil {
		return errKey
	}
	raw, err := v.aead.Open(nil, nil, row.Payload, associatedData(id))
	if err != nil {
		return errDecrypt
	}
	defer clear(raw)
	if err := json.Unmarshal(raw, value); err != nil {
		return errDecrypt
	}
	return nil
}

func disconnect(app core.App, id string) error {
	_, err := app.DB().Delete("_nb_connector_config", dbx.HashExp{"id": id}).Execute()
	return err
}
