// Package quiet schedules maintenance with one timer, armed only when work is due.
package quiet

import (
	"sync"
	"sync/atomic"
	"time"
)

// Quantum is the maximum extra wait added to a deferred maintenance deadline.
const Quantum = 5 * time.Second

type task struct {
	at  time.Time
	run func()
}

type Scheduler struct {
	mu      sync.Mutex
	pending map[string]task
	running map[string]bool
	change  chan struct{}
	done    chan struct{}
	stopped chan struct{}
	closed  bool
	workers sync.WaitGroup
	wakes   atomic.Uint64
}

func New() *Scheduler {
	s := &Scheduler{pending: make(map[string]task), running: make(map[string]bool), change: make(chan struct{}, 1), done: make(chan struct{}), stopped: make(chan struct{})}
	go s.loop()
	return s
}

// Request queues at most one future invocation per key, using the earlier
// deadline when a request arrives while another invocation is pending. A zero
// deadline is immediate. Deferred work rounds up to a shared wall-clock slot.
// Invocations of the same key never overlap. An immediate request is not tied
// to the timer, including a request made during the current invocation.
func (s *Scheduler) Request(key string, at time.Time, run func()) {
	if !at.IsZero() {
		rounded := at.Truncate(Quantum)
		if rounded.Before(at) {
			at = rounded.Add(Quantum)
		}
	}
	s.RequestExact(key, at, run)
}

// RequestExact preserves an existing service deadline that cannot tolerate
// the maintenance quantum, for example a five-second push delivery window.
func (s *Scheduler) RequestExact(key string, at time.Time, run func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if prev, exists := s.pending[key]; exists && (prev.at.IsZero() || (!at.IsZero() && !at.Before(prev.at))) {
		return
	}
	s.pending[key] = task{at, run}
	s.notify()
}

func (s *Scheduler) Cancel(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.pending[key]; exists {
		delete(s.pending, key)
		s.notify()
	}
}

func (s *Scheduler) TimerWakes() uint64 { return s.wakes.Load() }

func (s *Scheduler) Close() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.done)
	}
	s.mu.Unlock()
	<-s.stopped
	s.workers.Wait()
}

func (s *Scheduler) notify() {
	select {
	case s.change <- struct{}{}:
	default:
	}
}

func (s *Scheduler) loop() {
	defer close(s.stopped)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		var next time.Time
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		now := time.Now()
		for key, t := range s.pending {
			if s.running[key] {
				continue
			}
			if !t.at.After(now) {
				delete(s.pending, key)
				s.running[key] = true
				s.workers.Add(1)
				go s.run(key, t.run)
			} else if next.IsZero() || t.at.Before(next) {
				next = t.at
			}
		}
		s.mu.Unlock()
		var alarm <-chan time.Time
		if !next.IsZero() {
			timer.Reset(time.Until(next))
			alarm = timer.C
		}
		select {
		case <-s.done:
			return
		case <-s.change:
			timer.Stop()
		case <-alarm:
			s.wakes.Add(1)
		}
	}
}

func (s *Scheduler) run(key string, fn func()) {
	defer s.workers.Done()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.running, key)
		if _, ok := s.pending[key]; ok {
			s.notify()
		}
	}()
	fn()
}
