//go:build linux || darwin

package recovery

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/segz7448/novabase/core"
)

// A container volume such as /pb_data has a parent the service cannot write.
func TestOwnerRecoveryUnwritableParent(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	f := fixture(t)
	parent := t.TempDir()
	data := filepath.Join(parent, "pb_data")
	ta(t, f.service.app.ClearBootstrap())
	ta(t, os.Rename(f.service.app.DataDir(), data))
	ta(t, os.Chmod(parent, 0500))
	t.Cleanup(func() { _ = os.Chmod(parent, 0700) })

	app := core.NewBaseApp(core.BaseAppConfig{DataDir: data})
	t.Setenv("NOVABASE_RESCUE_DIR", "")
	root, err := rescueRoot(app)
	ta(t, err)
	if want := filepath.Join(data, rescueDirName); root != want {
		t.Fatalf("rescue root %q, want %q", root, want)
	}
	s := &ownerService{app: app, version: "next-version", root: root}
	handler, err := s.Prepare(t.Context())
	ta(t, err)
	if handler != nil {
		t.Fatal("a healthy deployment on a volume started in recovery mode")
	}
	if !hasSnapshot(root) {
		t.Fatal("no rescue snapshot before the version change")
	}
	if _, err = s.guard(true); err == nil {
		t.Fatal("a second process could take the deployment exclusively")
	}
	s.Release()

	// Lose the primary database and restore it from inside the volume.
	entries, err := os.ReadDir(root)
	ta(t, err)
	id := entries[0].Name()
	all, err := os.ReadDir(data)
	ta(t, err)
	for _, e := range all {
		if e.Name() != rescueDirName {
			ta(t, os.RemoveAll(filepath.Join(data, e.Name())))
		}
	}
	r, err := s.inspect(t.Context())
	ta(t, err)
	if r.fresh || r.fault == "" {
		t.Fatal("a lost database was mistaken for a fresh install")
	}
	ta(t, s.restoreSnapshot(t.Context(), id, f.code))
	r, err = s.inspect(t.Context())
	ta(t, err)
	if r.fault != "" || r.admins != 1 || r.records != 1 {
		t.Fatalf("unexpected restore: %q, %d admins, %d records", r.fault, r.admins, r.records)
	}
}
