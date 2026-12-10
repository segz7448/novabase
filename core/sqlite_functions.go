//go:build !no_default_driver

package core

import (
	"crypto/sha256"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"

	"modernc.org/sqlite"
)

var sqliteFunctionName = regexp.MustCompile(`^nb_[a-z0-9_]{1,60}$`)

// RegisterSQLiteScalarFunction installs a trusted Go function in the embedded
// SQLite driver. Call it during program startup, before any database is opened.
// This is a build-time extension point, not an SQL or native module loader.
func RegisterSQLiteScalarFunction(name string, argumentCount int32, deterministic bool, fn func([]driver.Value) (driver.Value, error)) error {
	if !sqliteFunctionName.MatchString(name) || argumentCount < 0 || argumentCount > 32 || fn == nil {
		return errors.New("expected an nb_ function name, zero to 32 arguments, and a Go callback")
	}
	wrapped := func(_ *sqlite.FunctionContext, v []driver.Value) (driver.Value, error) { return fn(v) }
	if deterministic {
		return sqlite.RegisterDeterministicScalarFunction(name, argumentCount, wrapped)
	}
	return sqlite.RegisterScalarFunction(name, argumentCount, wrapped)
}

func init() {
	for name, fn := range map[string]func([]driver.Value) (driver.Value, error){
		"nb_sha256": func(args []driver.Value) (driver.Value, error) {
			var input []byte
			switch v := args[0].(type) {
			case nil:
				return nil, nil
			case string:
				input = []byte(v)
			case []byte:
				input = v
			default:
				return nil, errors.New("expected text or blob")
			}
			h := sha256.Sum256(input)
			return hex.EncodeToString(h[:]), nil
		},
		"nb_lower": func(args []driver.Value) (driver.Value, error) {
			if args[0] == nil {
				return nil, nil
			}
			text, ok := args[0].(string)
			if !ok {
				return nil, errors.New("expected text")
			}
			return strings.ToLower(text), nil
		},
	} {
		if err := RegisterSQLiteScalarFunction(name, 1, true, fn); err != nil {
			panic(err)
		}
	}
}
