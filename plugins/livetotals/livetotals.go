// Package livetotals pushes record counts and sums to subscribed clients over
// the existing realtime connection whenever the underlying data changes.
//
// Topic form: novabase-totals/{collection}?metrics=a,b&filter=<urlencoded>.
// It is opt-in through the same NOVABASE_AGGREGATES selection as the aggregate
// endpoint and applies the collection list rule of each subscriber.
//
// Turbo Engine X100: writers only set a flag. One background loop recomputes
// after commit, coalesces bursts, runs identical queries once for all their
// subscribers, pushes only changed totals and backs off in proportion to what
// the last recomputation cost.
package livetotals

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/router"
	"github.com/segz7448/novabase/tools/subscriptions"
)

// TopicPrefix starts every live totals subscription topic.
const TopicPrefix = "novabase-totals/"

const (
	maxTopicFilter   = 500
	maxPerClient     = 32
	parallelQueries  = 4
	lastKeyPrefix    = "nbTotals:"
	deliveryAttempts = 10
)

// Timing bounds the background loop.
type Timing struct {
	// MinGap is the shortest pause between two recomputations (default 100ms, so at most ten updates a second).
	MinGap time.Duration
	// MaxGap caps the cost based back off (default 2s).
	MaxGap time.Duration
	// CatchUp re-checks all subscriptions to pick up raw SQL writes, writes of
	// other processes and time based rules (default 15s).
	CatchUp time.Duration
}

type topic struct{ collection, metrics, filter string }

func parseTopic(raw string) (topic, bool) {
	rest, ok := strings.CutPrefix(raw, TopicPrefix)
	if !ok {
		return topic{}, false
	}
	col, rawQuery, _ := strings.Cut(rest, "?")
	q, err := url.ParseQuery(rawQuery)
	if err != nil || col == "" {
		return topic{}, false
	}
	t := topic{collection: col, metrics: q.Get("metrics"), filter: q.Get("filter")}
	return t, len(t.filter) <= maxTopicFilter
}

type service struct {
	app       core.App
	selection apis.AggregateSelection
	timing    Timing

	mu      sync.Mutex
	changed map[string]bool // collection ids written since the last pass
	all     bool            // recheck everything
	wake    chan struct{}
	start   sync.Once
	stop    context.CancelFunc
}

// Register enables live totals for the aggregate selection; an empty selection
// keeps the feature off and binds nothing.
func Register(app core.App, selection string, timing ...Timing) error {
	if strings.TrimSpace(selection) == "" {
		return nil
	}
	sel, err := apis.ParseAggregateSelection(selection)
	if err != nil {
		return err
	}
	s := &service{app: app, selection: sel, changed: map[string]bool{}, wake: make(chan struct{}, 1)}
	if len(timing) > 0 {
		s.timing = timing[0]
	}
	if s.timing.MinGap <= 0 {
		s.timing.MinGap = 100 * time.Millisecond
	}
	if s.timing.MaxGap <= 0 {
		s.timing.MaxGap = 2 * time.Second
	}
	if s.timing.CatchUp <= 0 {
		s.timing.CatchUp = 15 * time.Second
	}

	app.OnRealtimeSubscribeRequest().Bind(&hook.Handler[*core.RealtimeSubscribeRequestEvent]{Priority: -9999, Func: s.onSubscribe})

	// only the client and identity a total was computed for may receive it
	app.OnRealtimeMessageSend().Bind(&hook.Handler[*core.RealtimeMessageEvent]{Priority: -9999, Func: func(e *core.RealtimeMessageEvent) error {
		if !strings.HasPrefix(e.Message.Name, TopicPrefix) {
			return e.Next()
		}
		guard, _ := e.Message.Guard.(deliveryGuard)
		auth, _ := e.Client.Get(apis.RealtimeClientAuthKey).(*core.Record)
		if auth == nil || guard.client != e.Client.Id() || !e.Client.HasSubscription(e.Message.Name) {
			return nil
		}
		// The auth record changed while this total was waiting to be sent, so
		// the list rule may now give a different answer. Compute it again.
		if guard.auth != auth {
			e.Client.Unset(lastKeyPrefix + e.Message.Name)
			s.markAll()
			return nil
		}
		return e.Next()
	}})

	record := func(e *core.RecordEvent) error {
		s.mark(e.Record.Collection().Id)
		return e.Next()
	}
	app.OnRecordAfterCreateSuccess().BindFunc(record)
	app.OnRecordAfterUpdateSuccess().BindFunc(record)
	app.OnRecordAfterDeleteSuccess().BindFunc(record)

	schema := func(e *core.CollectionEvent) error {
		s.markAll()
		return e.Next()
	}
	app.OnCollectionAfterUpdateSuccess().BindFunc(schema)
	app.OnCollectionAfterDeleteSuccess().BindFunc(schema)

	app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error {
		s.mu.Lock()
		if s.stop != nil {
			s.stop()
		}
		s.mu.Unlock()
		return e.Next()
	})
	return nil
}

func (s *service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *service) mark(collectionId string) {
	s.mu.Lock()
	running := s.stop != nil
	if running {
		s.changed[collectionId] = true
	}
	s.mu.Unlock()
	if running {
		s.signal()
	}
}

func (s *service) markAll() {
	s.mu.Lock()
	s.all = true
	s.mu.Unlock()
	s.signal()
}

func (s *service) onSubscribe(e *core.RealtimeSubscribeRequestEvent) error {
	var topics []string
	for _, name := range e.Subscriptions {
		if !strings.HasPrefix(name, TopicPrefix) {
			continue
		}
		t, ok := parseTopic(name)
		if !ok {
			return e.BadRequestError("Malformed live totals topic.", nil)
		}
		if e.Auth == nil {
			return e.ForbiddenError("Live totals require an authenticated user.", nil)
		}
		col, err := e.App.FindCachedCollectionByNameOrId(t.collection)
		if err != nil {
			return e.NotFoundError("Collection not found.", nil)
		}
		if _, err := s.selection.Prepare(e.App, col, requestInfo(e.Auth), t.metrics, t.filter); err != nil {
			return err
		}
		topics = append(topics, name)
	}
	if len(topics) > maxPerClient {
		return e.BadRequestError("Too many live totals subscriptions.", nil)
	}

	if len(topics) > 0 {
		s.run() // start before the first write can race the subscription
	}
	if err := e.Next(); err != nil {
		return err
	}
	for _, name := range topics {
		e.Client.Unset(lastKeyPrefix + name) // always answer a (re)subscribe
	}
	if len(topics) > 0 {
		s.signal()
	}
	return nil
}

func requestInfo(auth *core.Record) *core.RequestInfo {
	return &core.RequestInfo{Auth: auth, Method: "GET", Context: core.RequestInfoContextDefault}
}

func (s *service) run() {
	s.start.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		s.mu.Lock()
		s.stop = cancel
		s.mu.Unlock()
		go s.loop(ctx)
	})
}

func (s *service) loop(ctx context.Context) {
	catchUp := time.NewTicker(s.timing.CatchUp)
	defer catchUp.Stop()
	for {
		full := false
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-catchUp.C:
			full = true
		}

		s.mu.Lock()
		changed, all := s.changed, s.all || full
		s.changed, s.all = map[string]bool{}, false
		s.mu.Unlock()

		started := time.Now()
		s.pass(ctx, changed, all)

		gap := min(max(4*time.Since(started), s.timing.MinGap), s.timing.MaxGap)
		select {
		case <-ctx.Done():
			return
		case <-time.After(gap):
		}
	}
}

type waiter struct {
	client subscriptions.Client
	topic  string
	auth   *core.Record // identity the total is computed for
}

type deliveryGuard struct {
	client string
	auth   *core.Record
}

type job struct {
	query   *apis.PreparedAggregate
	err     error
	waiters []waiter
}

// pass recomputes every subscription that the changes may have affected.
func (s *service) pass(ctx context.Context, changed map[string]bool, all bool) {
	defer func() {
		if r := recover(); r != nil {
			s.app.Logger().Error("live totals pass failed", "error", r)
		}
	}()

	jobs := map[string]*job{}
	for _, client := range s.app.SubscriptionsBroker().Clients() {
		if client.IsDiscarded() {
			continue
		}
		auth, _ := client.Get(apis.RealtimeClientAuthKey).(*core.Record)
		if auth == nil {
			continue
		}
		for name := range client.Subscriptions(TopicPrefix) {
			t, ok := parseTopic(name)
			if !ok {
				continue
			}
			col, err := s.app.FindCachedCollectionByNameOrId(t.collection)
			if err != nil {
				addJob(jobs, "missing:"+t.collection, waiter{client, name, auth}, func() (*apis.PreparedAggregate, error) {
					return nil, router.NewNotFoundError("Collection not found.", nil)
				})
				continue
			}

			// without a list rule or with a public one only this collection
			// matters; other rules may read any collection
			public := col.ListRule != nil && *col.ListRule == ""
			affected := all || changed[col.Id] || (!public && len(changed) > 0)
			if !affected && client.Get(lastKeyPrefix+name) != nil {
				continue
			}

			// identical questions with identical access are asked once
			who := ""
			switch {
			case auth.IsSuperuser():
				who = "superuser"
			case col.ListRule != nil && strings.Contains(*col.ListRule, "@request."):
				who = auth.Collection().Id + "/" + auth.Id
			}
			key := col.Id + "\x00" + t.metrics + "\x00" + t.filter + "\x00" + who
			addJob(jobs, key, waiter{client, name, auth}, func() (*apis.PreparedAggregate, error) {
				return s.selection.Prepare(s.app, col, requestInfo(auth), t.metrics, t.filter)
			})
		}
	}

	var wg sync.WaitGroup
	slots := make(chan struct{}, parallelQueries)
	for _, j := range jobs {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					s.app.Logger().Error("live totals query failed", "error", r)
				}
				<-slots
				wg.Done()
			}()
			s.deliver(ctx, j)
		}()
	}
	wg.Wait()
}

func addJob(jobs map[string]*job, key string, w waiter, prepare func() (*apis.PreparedAggregate, error)) {
	j := jobs[key]
	if j == nil {
		j = &job{}
		j.query, j.err = prepare()
		jobs[key] = j
	}
	j.waiters = append(j.waiters, w)
}

func (s *service) deliver(ctx context.Context, j *job) {
	var payload any
	err := j.err
	if err == nil {
		payload, err = j.query.Run(ctx)
	}
	if err != nil {
		// tell the client its totals are no longer valid instead of leaving stale ones
		var apiErr *router.ApiError
		if !errors.As(err, &apiErr) {
			apiErr = router.ToApiError(err)
		}
		payload = map[string]any{"error": map[string]any{"status": apiErr.Status, "message": apiErr.Message}}
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	s.send(j.waiters, data)
}

// send offers the value to every subscriber that does not have it yet. Readers
// that are busy are retried together, so one slow connection never delays the
// others and a wedged or closing one is never blocked on.
func (s *service) send(waiters []waiter, data []byte) {
	value := string(data)
	pending := make([]waiter, 0, len(waiters))
	for _, w := range waiters {
		if last, _ := w.client.Get(lastKeyPrefix + w.topic).(string); last != value {
			pending = append(pending, w)
		}
	}

	for attempt := 0; len(pending) > 0 && attempt < deliveryAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Millisecond)
		}
		busy := pending[:0]
		for _, w := range pending {
			switch {
			case subscriptions.TrySend(w.client, subscriptions.Message{Name: w.topic, Data: data, Guard: deliveryGuard{w.client.Id(), w.auth}}):
				w.client.Set(lastKeyPrefix+w.topic, value)
			case !w.client.IsDiscarded():
				busy = append(busy, w)
			}
		}
		pending = busy
	}

	for _, w := range pending {
		w.client.Unset(lastKeyPrefix + w.topic) // offer the newest value again
	}
	if len(pending) > 0 {
		s.signal()
	}
}
