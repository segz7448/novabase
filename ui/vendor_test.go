//go:build !no_ui

package ui

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"testing"
)

// The browser database ships the SQLite project's own WebAssembly build
// (npm @sqlite.org/sqlite-wasm 3.55.0-build1). Changing these files is a
// deliberate upgrade: verify the new package and update the hashes with it.
func TestVendoredBrowserSQLiteIsUnmodified(t *testing.T) {
	for name, want := range map[string]string{
		"novabase/sqlite/sqlite3.mjs":  "95029f9310456109eb7bc51e62ff1321ec712b35cd992b5322d0f543e978edd9",
		"novabase/sqlite/sqlite3.wasm": "179b9ead9276152427a51ff88a9e670fb35a13ff432713f9fdf0a4788ecdb3b5",
	} {
		data, err := fs.ReadFile(DistDirFS, name)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Fatalf("%s changed: %s", name, got)
		}
	}
}
