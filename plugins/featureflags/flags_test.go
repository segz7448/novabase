package featureflags

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/segz7448/novabase"
)

func TestCohortsAreStableAndExpand(t *testing.T) {
	var atFive, atTwenty int
	for i := range 10000 {
		id := fmt.Sprintf("users:%d", i)
		five := Config{RolloutEnabled: true, RolloutPercent: 5}
		twenty := Config{RolloutEnabled: true, RolloutPercent: 20}
		inFive, inTwenty := selected(five, "checkout", id), selected(twenty, "checkout", id)
		if inFive {
			atFive++
			if !inTwenty || !selected(five, "checkout", id) {
				t.Fatal("a stable cohort member was lost")
			}
		}
		if inTwenty {
			atTwenty++
		}
		if !selected(Config{DefaultEnabled: true}, "checkout", id) {
			t.Fatal("0% did not use the default")
		}
		if selected(Config{DefaultEnabled: true, RolloutPercent: 100}, "checkout", id) {
			t.Fatal("100% did not use the rollout value")
		}
	}
	if atFive < 400 || atFive > 600 || atTwenty < 1800 || atTwenty > 2200 {
		t.Fatalf("unexpected cohort sizes: 5%%=%d, 20%%=%d", atFive, atTwenty)
	}
}

func TestVersionHistoryRetentionAndConcurrentWriteGuard(t *testing.T) {
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	MustRegister(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	for i := range maxVersions + 1 {
		r, err := change(app, "test", "admin", i, 0, Config{RolloutPercent: i % 2})
		if err != nil || r.Version != i+1 {
			t.Fatalf("save %d: %+v (%v)", i+1, r, err)
		}
	}
	if _, err := change(app, "test", "admin", maxVersions, 0, Config{}); !errors.Is(err, errStale) {
		t.Fatalf("stale write: %v", err)
	}
	if _, err := change(app, "test", "admin", maxVersions+1, 1, Config{}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expired history: %v", err)
	}
	r, err := change(app, "test", "admin", maxVersions+1, 2, Config{})
	if err != nil || r.Version != maxVersions+2 || r.RestoredFrom != 2 || r.RolloutPercent != 1 {
		t.Fatalf("rollback: %+v (%v)", r, err)
	}
	stored, err := current(app, "test")
	if err != nil || stored != r {
		t.Fatalf("active revision: %+v (%v)", stored, err)
	}
}
