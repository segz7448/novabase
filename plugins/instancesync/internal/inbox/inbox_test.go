package inbox

import (
	"errors"
	"testing"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
)

func TestReceiptIsAtomicAndSurvivesReopen(t *testing.T) {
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
	w := Window{Sender: "nova-node-A-unique", Epoch: "nova-incarnation-1", After: 5, Head: 10}
	check(Enroll(app, w.Sender, w.Epoch, w.After))
	_, err = app.DB().NewQuery("CREATE TABLE sync_example(n INTEGER NOT NULL)").Execute()
	check(err)
	insert := func(tx core.App) error {
		_, err := tx.DB().NewQuery("INSERT INTO sync_example VALUES(1),(2)").Execute()
		return err
	}
	lost := errors.New("simulated apply failure")
	if _, err := Apply(app, w, func(tx core.App) error {
		if err := insert(tx); err != nil {
			return err
		}
		return lost
	}); !errors.Is(err, lost) {
		t.Fatal(err)
	}
	var n int
	check(app.DB().NewQuery("SELECT count(*) FROM sync_example").Row(&n))
	if n != 0 {
		t.Fatal("partial window committed")
	}
	if replay, err := Apply(app, w, insert); replay || err != nil {
		t.Fatal(replay, err)
	}
	check(app.ResetBootstrapState())
	check(app.Bootstrap())
	if replay, err := Apply(app, w, insert); !replay || err != nil {
		t.Fatal(replay, err)
	}
	check(app.DB().NewQuery("SELECT count(*) FROM sync_example").Row(&n))
	if n != 2 {
		t.Fatal("window replayed", n)
	}
	for _, test := range []struct {
		after, head int64
		epoch       string
		err         error
	}{
		{11, 12, w.Epoch, ErrGap}, {9, 11, w.Epoch, ErrOverlap}, {10, 11, "nova-incarnation-2", ErrEpoch},
	} {
		next := Window{w.Sender, test.epoch, test.after, test.head}
		if _, err := Apply(app, next, func(core.App) error { t.Error("unsafe window applied"); return nil }); !errors.Is(err, test.err) {
			t.Fatal(err)
		}
	}
}
