//go:build !no_default_driver

package core_test

import (
	"path/filepath"
	"testing"

	"github.com/segz7448/novabase/core"
)

// Turning the writer-side checkpoint off for data.db must leave auxiliary.db on
// the SQLite default, or the request log WAL grows without bound.
func TestWALAutoCheckpointSkipsAuxiliaryDB(t *testing.T) {
	previous := core.WALAutoCheckpoint
	core.WALAutoCheckpoint = 0
	defer func() { core.WALAutoCheckpoint = previous }()

	for name, expected := range map[string]int{"data.db": 0, "auxiliary.db": 1000} {
		db, err := core.DefaultDBConnect(filepath.Join(t.TempDir(), name))
		if err != nil {
			t.Fatal(err)
		}
		var pages int
		err = db.NewQuery("PRAGMA wal_autocheckpoint").Row(&pages)
		_ = db.Close()
		if err != nil {
			t.Fatal(err)
		}
		if pages != expected {
			t.Errorf("%s: wal_autocheckpoint = %d, expected %d", name, pages, expected)
		}
	}
}
