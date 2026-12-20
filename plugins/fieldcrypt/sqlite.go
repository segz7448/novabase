//go:build !no_default_driver

package fieldcrypt

import (
	"database/sql/driver"
	"strings"

	"github.com/segz7448/novabase/core"
)

func storageDBSupported() bool { return true }

// SQLite checks authenticated ciphertext on both INSERT and UPDATE, including
// direct SQL. A database connection without this Go function fails closed.
func init() {
	err := core.RegisterSQLiteScalarFunction("nb_crypt_storage_valid", 4, false, func(args []driver.Value) (driver.Value, error) {
		collection, cOK := args[0].(string)
		field, fOK := args[1].(string)
		id, idOK := args[2].(string)
		value, vOK := args[3].(string)
		if cOK && fOK && idOK && args[3] == nil && jsonEnvelope(collection, field) {
			return int64(1), nil
		}
		if !cOK || !fOK || !idOK || !vOK {
			return int64(0), nil
		}
		if storageBlank(collection, field, value) {
			return int64(1), nil
		}
		if !jsonEnvelope(collection, field) && !strings.HasPrefix(value, storagePrefix) {
			return int64(0), nil
		}
		key, err := masterKey()
		if err != nil {
			return int64(0), nil
		}
		if _, err := openStorage(key, collection, field, id, value); err != nil {
			return int64(0), nil
		}
		return int64(1), nil
	})
	if err != nil {
		panic(err)
	}
}
