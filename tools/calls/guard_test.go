package calls

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCallsDeviceProtectionKeepsExistingRoomButDeniesNewSessions(t *testing.T) {
	now := time.Now().UTC()
	file := filepath.Join(t.TempDir(), "fixture-device.json")
	store := func(heat, pct float64, charging bool, at time.Time) {
		t.Helper()
		raw, err := json.Marshal(deviceReading{at, &pct, &heat, &charging})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	store(35, 60, false, now)
	g := newGuard(DeviceGuardConfig{TelemetryFile: file})
	g.sample(now)
	s, err := New(Config{BindIP: "127.0.0.1", nodeGuard: g, RelayMin: 24000, RelayMax: 24127})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first, err := s.JoinSingle("room", "user:first", "First")
	if err != nil {
		t.Fatal(err)
	}
	store(45, 60, false, now)
	if !g.sample(now) || !g.audioOnly() || g.protected() {
		t.Fatal(g.status())
	}
	if rows, e := s.Roster("room", "user:first", first.ID); e != nil || len(rows) != 1 || !rows[0].AudioOnly {
		t.Fatalf("existing participant did not receive audio-only guard: %v %v", rows, e)
	}
	store(48, 7, false, now)
	if !g.sample(now) || !g.protected() {
		t.Fatal(g.status())
	}
	if _, err := s.JoinSingle("room", "user:first", "First"); !errors.Is(err, ErrDeviceGuard) {
		t.Fatalf("critical guard did not reject rejoin: %v", err)
	}
	if _, err := s.Roster("room", "user:first", first.ID); err != nil {
		t.Fatal("rejected rejoin invalidated existing session", err)
	}
	g.sample(now.Add(time.Minute))
	if !g.protected() || g.status().TelemetryFresh {
		t.Fatal("stale reading cleared or appeared fresh", g.status())
	}
	store(39, 55, true, now.Add(time.Minute))
	g.sample(now.Add(time.Minute))
	if !g.protected() {
		t.Fatal("first recovery sample released guard")
	}
	g.sample(now.Add(time.Minute + guardSamples))
	if g.audioOnly() {
		t.Fatal(g.status())
	}
	if _, err := s.Join("room", "user:next", "Next"); err != nil {
		t.Fatal("new join not restored", err)
	}
}
