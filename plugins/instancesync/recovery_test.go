package instancesync

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/segz7448/novabase/plugins/instancesync/internal/pair"
	"github.com/segz7448/novabase/plugins/sqlitereplica"
	"github.com/segz7448/novabase/tests"
)

func TestRecoverySnapshotDetachesWithoutMutatingSource(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(pair.Install(app))
	_, err = app.DB().NewQuery(`CREATE TABLE retained_table(x); INSERT INTO retained_table VALUES('retained')`).Execute()
	check(err)
	out := filepath.Join(t.TempDir(), "recovery.db")
	check(RecoverySnapshot(context.Background(), app, out))
	if err := RecoverySnapshot(context.Background(), app, out); err == nil {
		t.Fatal("overwrote snapshot")
	}
	if !app.HasTable("_nb_instance_inbox") {
		t.Fatal("source removed")
	}
	db, err := sqlitereplica.OpenReadOnly(out)
	check(err)
	defer db.Close()
	var x string
	check(db.QueryRow(`SELECT x FROM retained_table`).Scan(&x))
	if x != "retained" {
		t.Fatal(x)
	}
	var n int
	check(db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name GLOB '_nb_instance_*'`).Scan(&n))
	if n != 0 {
		t.Fatal("pair metadata leaked into recovery snapshot", n)
	}
}
