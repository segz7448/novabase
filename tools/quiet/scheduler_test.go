package quiet

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestIdleAndDemand(t *testing.T) {
	s := New()
	t.Cleanup(s.Close)
	if s.TimerWakes() != 0 {
		t.Fatal("new scheduler woke with no work")
	}
	ready := make(chan struct{})
	s.Request("work", time.Now().Add(time.Hour), func() { t.Error("obsolete deadline ran") })
	s.Request("work", time.Time{}, func() { close(ready) })
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("work did not wake on demand")
	}
	if s.TimerWakes() != 0 {
		t.Fatal("immediate work waited on a timer")
	}
}

func TestCoalescedDeadlinesAndCancellation(t *testing.T) {
	s := New()
	t.Cleanup(s.Close)
	ready := make(chan string, 2)
	// Past due times on one exact shared boundary exercise the same path
	// without introducing a five-second wait into the unit suite.
	deadline := time.Now().Truncate(Quantum).Add(-Quantum)
	s.Request("b", time.Now().Add(time.Hour), func() { t.Error("cancelled work ran") })
	s.Cancel("b")
	s.Request("a", deadline, func() { ready <- "a" })
	s.Request("b", deadline, func() { ready <- "b" })
	got := map[string]bool{}
	for len(got) < 2 {
		select {
		case name := <-ready:
			got[name] = true
		case <-time.After(time.Second):
			t.Fatal(got)
		}
	}
}

func TestWorkArrivingDuringInvocationDoesNotOverlap(t *testing.T) {
	s := New()
	t.Cleanup(s.Close)
	started, release, followup := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var active atomic.Int32
	s.Request("work", time.Time{}, func() { active.Add(1); close(started); <-release; active.Add(-1) })
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("first worker never started")
	}
	s.Request("work", time.Time{}, func() {
		if active.Load() != 0 {
			t.Error("same worker overlapped")
		}
		close(followup)
	})
	close(release)
	select {
	case <-followup:
	case <-time.After(time.Second):
		t.Fatal("pending wake lost")
	}
}
