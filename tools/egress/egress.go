// Package egress provides a tiny in-memory registry of the outbound HTTP
// calls made from the JSVM ($http.send) so that the superuser UI can show
// which external hosts the app hooks/functions talk to.
//
// The registry is process-local and capped - it is an observability aid,
// not an audit log.
package egress

import (
	"net/url"
	"sort"
	"sync"
	"time"
)

const (
	maxEntries = 500
	maxRecent  = 100
)

// Entry aggregates the outbound calls per host+method pair.
type Entry struct {
	Host       string    `json:"host"`
	Method     string    `json:"method"`
	Count      int       `json:"count"`
	LastStatus int       `json:"lastStatus"`
	LastError  string    `json:"lastError,omitempty"`
	LastSeen   time.Time `json:"lastSeen"`
	AvgMs      float64   `json:"avgMs"`
	totalMs    float64
}

// Call is a single recent outbound call.
type Call struct {
	Host     string    `json:"host"`
	Method   string    `json:"method"`
	URL      string    `json:"url"`
	Status   int       `json:"status"`
	Error    string    `json:"error,omitempty"`
	Duration float64   `json:"durationMs"`
	At       time.Time `json:"at"`
}

var registry = struct {
	sync.RWMutex
	entries map[string]*Entry
	recent  []Call
}{
	entries: map[string]*Entry{},
	recent:  []Call{},
}

// Record stores one outbound call. status is 0 when the request failed
// before receiving a response.
func Record(method, rawURL string, status int, callErr error, dur time.Duration) {
	u, err := url.Parse(rawURL)
	host, displayURL := "unknown", ""
	if err == nil && u.Host != "" && (u.Scheme == "https" || u.Scheme == "http") {
		host = u.Host
		// Paths, user information, query strings, and nested client errors
		// can carry credentials. Diagnostics show only the origin.
		displayURL = (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
	}
	errMsg := ""
	if callErr != nil {
		errMsg = "outbound request failed"
	}

	key := host + " " + method

	registry.Lock()
	defer registry.Unlock()

	e, ok := registry.entries[key]
	if !ok {
		if len(registry.entries) >= maxEntries {
			return // silently drop to avoid unbounded growth
		}
		e = &Entry{Host: host, Method: method}
		registry.entries[key] = e
	}

	e.Count++
	e.LastStatus = status
	e.LastError = errMsg
	e.LastSeen = time.Now()
	e.totalMs += float64(dur.Microseconds()) / 1000.0
	e.AvgMs = e.totalMs / float64(e.Count)

	registry.recent = append(registry.recent, Call{
		Host:     host,
		Method:   method,
		URL:      displayURL,
		Status:   status,
		Error:    errMsg,
		Duration: float64(dur.Microseconds()) / 1000.0,
		At:       e.LastSeen,
	})
	if len(registry.recent) > maxRecent {
		registry.recent = registry.recent[len(registry.recent)-maxRecent:]
	}
}

// List returns the aggregated entries sorted by host+method.
func List() []Entry {
	registry.RLock()
	defer registry.RUnlock()

	result := make([]Entry, 0, len(registry.entries))
	for _, e := range registry.entries {
		result = append(result, *e)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].Host+result[i].Method < result[j].Host+result[j].Method
	})
	return result
}

// Recent returns the most recent individual calls (newest last).
func Recent() []Call {
	registry.RLock()
	defer registry.RUnlock()

	result := make([]Call, len(registry.recent))
	copy(result, registry.recent)
	return result
}

// Reset clears the registry (used mostly in tests).
func Reset() {
	registry.Lock()
	defer registry.Unlock()
	registry.entries = map[string]*Entry{}
	registry.recent = []Call{}
}
