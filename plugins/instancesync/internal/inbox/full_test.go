package inbox

import (
	"errors"
	"fmt"
	"testing"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
	"modernc.org/sqlite"
)

// Use SQLite's own page allocation limit so execution reaches the real
// SQLITE_FULL and rollback paths without filling the host filesystem. This
// does not exercise OS-level ENOSPC or emulate a power loss.
func TestFullDatabaseDoesNotAcknowledgeWindow(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(Install(app))
	w := Window{Sender: "nova-node-A-unique", Epoch: "nova-incarnation-1", Head: 1}
	check(Enroll(app, w.Sender, w.Epoch, 0))
	write := app.NonconcurrentDB()
	_, err = write.NewQuery("CREATE TABLE sync_example(data BLOB NOT NULL)").Execute()
	check(err)
	var pages, actual int
	check(write.NewQuery("PRAGMA page_count").Row(&pages))
	check(write.NewQuery("PRAGMA max_page_count=" + fmt.Sprint(pages)).Row(&actual))
	if actual != pages {
		t.Fatal("did not reach SQLite page limit", pages, actual)
	}
	mutate := func(tx core.App) error {
		_, err := tx.DB().NewQuery("INSERT INTO sync_example VALUES(zeroblob(16777216))").Execute()
		return err
	}
	_, err = Apply(app, w, mutate)
	var full *sqlite.Error
	if !errors.As(err, &full) || full.Code() != 13 {
		t.Fatalf("expected SQLITE_FULL, got %v", err)
	}
	var n int
	check(write.NewQuery("SELECT count(*) FROM sync_example").Row(&n))
	if n != 0 {
		t.Fatal("partially applied", n)
	}
	check(write.NewQuery("PRAGMA max_page_count=2147483646").Row(&actual))
	if replay, err := Apply(app, w, mutate); replay || err != nil {
		t.Fatal("failed write must be retryable", replay, err)
	}
	if replay, err := Apply(app, w, mutate); !replay || err != nil {
		t.Fatal("retry not idempotent", replay, err)
	}
}
