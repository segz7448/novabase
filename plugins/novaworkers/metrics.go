package novaworkers

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/dop251/goja"
)

type metricKey struct {
	worker  string
	version int
}

type releaseCounter struct {
	invocations atomic.Uint64
	failures    atomic.Uint64
	timeouts    atomic.Uint64
}

type releaseMetric struct {
	Version     int    `json:"version"`
	Invocations uint64 `json:"invocations"`
	Failures    uint64 `json:"failures"`
	Timeouts    uint64 `json:"timeouts"`
}

type meters struct{ values sync.Map }

func (m *meters) record(worker string, version int, err error, status int) {
	key := metricKey{worker, version}
	value, ok := m.values.Load(key)
	if !ok {
		value, _ = m.values.LoadOrStore(key, &releaseCounter{})
	}
	counter := value.(*releaseCounter)
	counter.invocations.Add(1)
	if err != nil || status >= 500 {
		counter.failures.Add(1)
	}
	if isTimeout(err) {
		counter.timeouts.Add(1)
	}
}

func (m *meters) forWorker(worker string, releases []releaseRow) []releaseMetric {
	out := make([]releaseMetric, 0, len(releases))
	for _, release := range releases {
		item := releaseMetric{Version: release.Version}
		if v, ok := m.values.Load(metricKey{worker, release.Version}); ok {
			c := v.(*releaseCounter)
			item.Invocations, item.Failures, item.Timeouts = c.invocations.Load(), c.failures.Load(), c.timeouts.Load()
		}
		out = append(out, item)
	}
	return out
}

func isTimeout(err error) bool {
	var interrupted *goja.InterruptedError
	return errors.As(err, &interrupted) || errors.Is(err, timedOut) || errors.Is(err, context.DeadlineExceeded)
}
