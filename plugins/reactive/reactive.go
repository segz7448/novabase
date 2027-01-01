// Package reactive keeps the result of a saved SQL query live: subscribers get
// the rows again whenever they change, over the existing realtime connection.
//
// Topic: novabase-query/{name}. Queries are saved by a superuser in the
// _nb_queries collection. Changes are noticed with SQLite's data_version, so
// commits from the API, the SQL console, the CLI or another process all count.
package reactive

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/pgwire"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/subscriptions"
)

const (
	Collection  = "_nb_queries"
	TopicPrefix = "novabase-query/"

	accessSuperuser = "superuser"
	accessSignedIn  = "signedIn"

	maxPerClient = 16
	maxRows      = 1000
	maxBytes     = 1 << 20
	queryTimeout = 2 * time.Second
	lastKey      = "nbQuery:"
)

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

type service struct {
	app      core.App
	interval time.Duration

	mu    sync.Mutex
	stop  context.CancelFunc
	done  chan struct{}
	dirty bool // run every subscription on the next tick
}

// Register adds reactive queries. Nothing runs until someone subscribes.
// interval is how often to look for commits while there are subscribers.
func Register(app core.App, interval time.Duration) {
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	s := &service{app: app, interval: interval}

	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return ensureCollection(e.App)
	})
	app.OnRecordValidate(Collection).BindFunc(func(e *core.RecordEvent) error {
		if !namePattern.MatchString(e.Record.GetString("name")) {
			return errors.New("name: use lowercase letters, digits and underscores")
		}
		if err := check(e.Context, e.App, e.Record.GetString("sql")); err != nil {
			return err
		}
		return e.Next()
	})
	changed := func(e *core.RecordEvent) error {
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
		return e.Next()
	}
	app.OnRecordAfterUpdateSuccess(Collection).BindFunc(changed)
	app.OnRecordAfterDeleteSuccess(Collection).BindFunc(changed)

	app.OnRealtimeSubscribeRequest().Bind(&hook.Handler[*core.RealtimeSubscribeRequestEvent]{Priority: -9999, Func: s.onSubscribe})
	app.OnRealtimeMessageSend().Bind(&hook.Handler[*core.RealtimeMessageEvent]{Priority: -9999, Func: func(e *core.RealtimeMessageEvent) error {
		if !strings.HasPrefix(e.Message.Name, TopicPrefix) {
			return e.Next()
		}
		// rows computed for one identity never reach another
		g, _ := e.Message.Guard.(guard)
		auth, _ := e.Client.Get(apis.RealtimeClientAuthKey).(*core.Record)
		if auth == nil || g.client != e.Client.Id() || g.auth != auth || !e.Client.HasSubscription(e.Message.Name) {
			e.Client.Unset(lastKey + e.Message.Name)
			s.mu.Lock()
			s.dirty = true
			s.mu.Unlock()
			return nil
		}
		return e.Next()
	}})
	app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error {
		s.mu.Lock()
		stop, done := s.stop, s.done
		s.stop = nil
		s.mu.Unlock()
		if stop != nil {
			stop()
			<-done
		}
		return e.Next()
	})
}

func ensureCollection(app core.App) error {
	if _, err := app.FindCollectionByNameOrId(Collection); err == nil {
		return nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	c := core.NewBaseCollection(Collection)
	c.System = true
	c.Fields.Add(
		&core.TextField{Name: "name", Required: true},
		&core.TextField{Name: "sql", Required: true, Max: 5000},
		&core.SelectField{Name: "access", MaxSelect: 1, Values: []string{accessSuperuser, accessSignedIn}},
		&core.AutodateField{Name: "created", OnCreate: true},
	)
	c.AddIndex("idx_nb_queries_name", true, "name", "")
	return app.Save(c)
}

// check runs a new query once, so a broken one is refused when it is saved.
func check(ctx context.Context, app core.App, query string) error {
	db, conn, err := pgwire.OpenReadOnly(ctx, app.DataDir())
	if err != nil {
		return err
	}
	defer db.Close()
	defer conn.Close()
	_, err = run(ctx, conn, query, nil)
	if err != nil {
		return errors.New("sql: " + err.Error())
	}
	return nil
}

type result struct {
	Rows []map[string]any `json:"rows"`
}

// run binds :auth_id and :auth_collection from auth, never from the client.
func run(ctx context.Context, conn *sql.Conn, query string, auth *core.Record) (*result, error) {
	text, ok := pgwire.SingleSelect(query)
	if !ok {
		return nil, errors.New("save exactly one SELECT, WITH or VALUES statement")
	}
	var id, collection string
	if auth != nil {
		id, collection = auth.Id, auth.Collection().Name
	}
	var args []any
	if strings.Contains(text, ":auth_id") {
		args = append(args, sql.Named("auth_id", id))
	}
	if strings.Contains(text, ":auth_collection") {
		args = append(args, sql.Named("auth_collection", collection))
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := conn.QueryContext(ctx, text, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, c := range columns {
		if seen[c] {
			return nil, errors.New("give every column its own name: " + c)
		}
		seen[c] = true
	}
	out := &result{Rows: []map[string]any{}}
	values, targets := make([]any, len(columns)), make([]any, len(columns))
	for i := range values {
		targets[i] = &values[i]
	}
	size := 0
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(columns))
		for i, c := range columns {
			row[c] = values[i]
			switch v := values[i].(type) {
			case string:
				size += len(v)
			case []byte:
				size += len(v)
			}
			size += len(c) + 8
		}
		if len(out.Rows) >= maxRows || size > maxBytes {
			return nil, errors.New("result is over 1000 rows or 1 MB, add a LIMIT")
		}
		out.Rows = append(out.Rows, row)
	}
	return out, rows.Err()
}

func lookup(app core.App, name string, auth *core.Record) (*core.Record, bool) {
	r, err := app.FindFirstRecordByData(Collection, "name", name)
	if err != nil || auth == nil {
		return nil, false
	}
	return r, auth.IsSuperuser() || r.GetString("access") == accessSignedIn
}

func (s *service) onSubscribe(e *core.RealtimeSubscribeRequestEvent) error {
	var topics []string
	for _, topic := range e.Subscriptions {
		name, ok := strings.CutPrefix(topic, TopicPrefix)
		if !ok {
			continue
		}
		name, _, _ = strings.Cut(name, "?")
		// unknown and forbidden look the same
		if _, allowed := lookup(e.App, name, e.Auth); !allowed {
			return e.ForbiddenError("You cannot subscribe to this query.", nil)
		}
		topics = append(topics, topic)
	}
	if len(topics) > maxPerClient {
		return e.BadRequestError("Too many query subscriptions.", nil)
	}
	if err := e.Next(); err != nil {
		return err
	}
	if len(topics) > 0 {
		for _, topic := range topics {
			e.Client.Unset(lastKey + topic) // always answer a (re)subscribe
		}
		s.start()
	}
	return nil
}

func (s *service) start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirty = true
	if s.stop != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.stop, s.done = cancel, make(chan struct{})
	go s.loop(ctx, s.done)
}

func (s *service) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	var db *sql.DB
	var conn *sql.Conn
	closeDB := func() {
		if db != nil {
			_ = conn.Close()
			_ = db.Close()
			db = nil
		}
	}
	defer closeDB()
	var version int64
	var earliest time.Time
	tick := time.NewTicker(s.interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if !s.watched() {
			s.mu.Lock()
			if !s.dirty { // nobody joined since: stop until someone does
				s.stop = nil
				s.mu.Unlock()
				return
			}
			s.mu.Unlock()
		}
		if time.Now().Before(earliest) {
			continue
		}
		var err error
		if db == nil {
			if db, conn, err = pgwire.OpenReadOnly(ctx, s.app.DataDir()); err != nil {
				db = nil
				s.app.Logger().Error("reactive: cannot open the database", "error", err)
				earliest = time.Now().Add(5 * time.Second)
				continue
			}
			s.mu.Lock()
			s.dirty = true
			s.mu.Unlock()
		}
		var current int64
		if err := conn.QueryRowContext(ctx, "PRAGMA data_version").Scan(&current); err != nil {
			closeDB()
			continue
		}
		s.mu.Lock()
		due := s.dirty || current != version
		s.dirty = false
		s.mu.Unlock()
		if !due {
			continue
		}
		version = current
		started := time.Now()
		s.pass(ctx, conn)
		// back off in proportion to the work, so writes are never starved
		earliest = time.Now().Add(min(4*time.Since(started), 2*time.Second))
	}
}

func (s *service) watched() bool {
	for _, client := range s.app.SubscriptionsBroker().Clients() {
		if !client.IsDiscarded() && len(client.Subscriptions(TopicPrefix)) > 0 {
			return true
		}
	}
	return false
}

type guard struct {
	client string
	auth   *core.Record
}

func (s *service) pass(ctx context.Context, conn *sql.Conn) {
	defer func() {
		if r := recover(); r != nil {
			s.app.Logger().Error("reactive: pass failed", "error", r)
		}
	}()
	cache := map[string][]byte{} // identical questions are asked once
	for _, client := range s.app.SubscriptionsBroker().Clients() {
		if client.IsDiscarded() {
			continue
		}
		auth, _ := client.Get(apis.RealtimeClientAuthKey).(*core.Record)
		for topic := range client.Subscriptions(TopicPrefix) {
			name, _, _ := strings.Cut(strings.TrimPrefix(topic, TopicPrefix), "?")
			record, allowed := lookup(s.app, name, auth)
			var data []byte
			if !allowed {
				data = []byte(`{"error":"This query is no longer available."}`)
			} else {
				query := record.GetString("sql")
				key := record.Id + "\x00" + query
				if strings.Contains(query, ":auth_") {
					key += "\x00" + auth.Collection().Id + "/" + auth.Id
				}
				if data = cache[key]; data == nil {
					res, err := run(ctx, conn, query, auth)
					var payload any = res
					if err != nil {
						s.app.Logger().Warn("reactive: query failed", "query", name, "error", err)
						payload = map[string]string{"error": "The query failed, see the server log."}
					}
					if data, err = json.Marshal(payload); err != nil {
						continue
					}
					cache[key] = data
				}
			}
			if last, _ := client.Get(lastKey + topic).(string); last == string(data) {
				continue
			}
			if auth != nil && subscriptions.TrySend(client, subscriptions.Message{Name: topic, Data: data, Guard: guard{client.Id(), auth}}) {
				client.Set(lastKey+topic, string(data))
			} else {
				s.mu.Lock()
				s.dirty = true // a busy reader gets the newest value next time
				s.mu.Unlock()
			}
		}
	}
}
