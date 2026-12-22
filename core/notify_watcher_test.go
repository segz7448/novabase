package core_test

import (
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/store"
)

func TestNotifyWatcher_SettingsUpdate(t *testing.T) {
	t.Parallel()

	testEvents := store.New[core.App, int](nil)

	tmpDir := t.TempDir()

	app1 := core.NewBaseApp(core.BaseAppConfig{
		DataDir: tmpDir,
	})
	if err := app1.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app1.ClearBootstrap(); err != nil {
			t.Error(err)
		}
	})

	app2 := core.NewBaseApp(core.BaseAppConfig{
		DataDir: tmpDir,
	})
	if err := app2.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app2.ClearBootstrap(); err != nil {
			t.Error(err)
		}
	})

	timeout := time.After(3 * time.Second)
	done := make(chan []string, 1)

	app1.OnSettingsReload().BindFunc(func(e *core.SettingsReloadEvent) error {
		testEvents.SetFunc(app1, func(old int) int {
			return old + 1
		})
		return e.Next()
	})

	app2.OnSettingsReload().BindFunc(func(e *core.SettingsReloadEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		testEvents.SetFunc(app2, func(old int) int { return old + 1 })
		// Take the test snapshot after the reload, in the writer goroutine.
		select {
		case done <- slices.Clone(app2.Settings().SuperuserIPs):
		default:
		}
		return nil
	})

	// updating app1 settings should trigger a reload in app2
	app1.Settings().SuperuserIPs = []string{"127.0.0.1"}
	if err := app1.Save(app1.Settings()); err != nil {
		t.Fatal(err)
	}

	// wait for the event
	var app2SuperuserIPs []string
	select {
	case <-timeout:
		t.Fatal("app2 reload event timeout")
	case app2SuperuserIPs = <-done:
	}

	if app1Total := testEvents.Get(app1); app1Total != 1 {
		t.Fatalf("Expected 1 app1 event, got %d", app1Total)
	}

	if app2Total := testEvents.Get(app2); app2Total != 1 {
		t.Fatalf("Expected 1 app2 event, got %d", app2Total)
	}

	if len(app2SuperuserIPs) != 1 || app2SuperuserIPs[0] != "127.0.0.1" {
		t.Fatalf("Expected exactly 127.0.0.1 superuser IP in app2 settings event, got %v", app2SuperuserIPs)
	}
}

func TestNotifyWatcher_CollectionsUpdate(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()

	app1 := core.NewBaseApp(core.BaseAppConfig{
		DataDir: tmpDir,
	})
	if err := app1.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app1.ClearBootstrap(); err != nil {
			t.Error(err)
		}
	})

	app2 := core.NewBaseApp(core.BaseAppConfig{
		DataDir: tmpDir,
	})
	if err := app2.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app2.ClearBootstrap(); err != nil {
			t.Error(err)
		}
	})

	// Watch for observed cache states, not a fixed query count across a burst
	// whose three writes may be separated by more than a debounce interval.
	await := func(check func() bool) {
		t.Helper()
		timeout := time.NewTimer(3 * time.Second)
		defer timeout.Stop()
		clock := time.NewTicker(10 * time.Millisecond)
		defer clock.Stop()
		for !check() {
			select {
			case <-timeout.C:
				t.Fatal("other instance did not refresh its cached collections")
			case <-clock.C:
			}
		}
	}
	dummy := core.NewBaseCollection("notify_fixture")
	if err := app1.Save(dummy); err != nil {
		t.Fatal(err)
	}
	await(func() bool { _, err := app2.FindCachedCollectionByNameOrId(dummy.Id); return err == nil })
	dummy.Fields.Add(&core.TextField{Name: "changed"})
	if err := app1.Save(dummy); err != nil {
		t.Fatal(err)
	}
	await(func() bool {
		got, err := app2.FindCachedCollectionByNameOrId(dummy.Id)
		return err == nil && got.Fields.GetByName("changed") != nil
	})
	if err := app1.Delete(dummy); err != nil {
		t.Fatal(err)
	}
	await(func() bool {
		_, err := app2.FindCachedCollectionByNameOrId(dummy.Id)
		return errors.Is(err, sql.ErrNoRows)
	})
}
