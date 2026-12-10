//go:build !no_default_driver

package core_test

import (
	"path/filepath"
	"testing"

	"github.com/segz7448/novabase/core"
)

func TestEmbeddedSQLiteFunctions(t *testing.T) {
	db, err := core.DefaultDBConnect(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var sum, lower string
	if err := db.NewQuery(`SELECT nb_sha256('abc'), nb_lower('ÉXAMPLE')`).Row(&sum, &lower); err != nil {
		t.Fatal(err)
	}
	if sum != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" || lower != "éxample" {
		t.Fatalf("unexpected results: %s %s", sum, lower)
	}
	if err := db.NewQuery(`SELECT load_extension('disabled-fixture')`).Row(&sum); err == nil {
		t.Fatal("native extension loading unexpectedly enabled")
	}
}
