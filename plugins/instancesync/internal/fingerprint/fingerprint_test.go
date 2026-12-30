package fingerprint

import (
	"context"
	"database/sql"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/tests"
)

func TestFingerprintSeparatesTypeAndIgnoresInsertionOrder(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	a, err := tests.NewTestApp()
	check(err)
	t.Cleanup(a.Cleanup)
	b, err := tests.NewTestApp()
	check(err)
	t.Cleanup(b.Cleanup)
	for _, app := range []*tests.TestApp{a, b} {
		_, err := app.DB().NewQuery(`CREATE TABLE digest_test(id TEXT PRIMARY KEY, val, text)`).Execute()
		check(err)
	}
	_, err = a.DB().NewQuery(`INSERT INTO digest_test VALUES('y',x'3132',NULL),('x',12,'simple')`).Execute()
	check(err)
	_, err = b.DB().NewQuery(`INSERT INTO digest_test VALUES('x',12,'simple'),('y',x'3132',NULL)`).Execute()
	check(err)
	scope := []Scope{{Table: "digest_test", Columns: []string{"val", "text"}, Schema: "test-v1"}}
	snap := func(app *tests.TestApp, scope []Scope) (out Snapshot, err error) {
		err = app.ConcurrentDB().(*dbx.DB).TransactionalContext(context.Background(), &sql.TxOptions{ReadOnly: true}, func(tx *dbx.Tx) error {
			var e error
			out, e = Read(context.Background(), tx, scope)
			return e
		})
		return
	}
	sa, err := snap(a, scope)
	check(err)
	sb, err := snap(b, scope)
	check(err)
	if sa != sb || sa.Rows != 2 {
		t.Fatal(sa, sb)
	}
	_, err = b.DB().NewQuery(`UPDATE digest_test SET val='12' WHERE id='x'`).Execute()
	check(err)
	sb, err = snap(b, scope)
	check(err)
	if sa.Digest == sb.Digest {
		t.Fatal("text and number treated alike")
	}
	if _, err := snap(a, []Scope{{Table: "digest_test", Columns: []string{"nonexistent"}, Schema: "test-v1"}}); err == nil {
		t.Fatal("unknown column accepted")
	}
}
