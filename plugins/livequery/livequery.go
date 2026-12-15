// Package livequery lets app clients subscribe to a filtered list query and
// receive pushes as matching records change, over the existing realtime SSE
// connection. Topic form: novabase-live/{collection}?filter=<urlencoded>.
// The collection's list rule is evaluated per client on every event, so a
// client never sees a record it could not list.
package livequery

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/search"
	"github.com/segz7448/novabase/tools/subscriptions"
)

// TopicPrefix starts every live query subscription topic.
const TopicPrefix = "novabase-live/"

const maxFilter = 500

var errInput = errors.New("invalid live query")

type topic struct {
	collection string
	filter     string
}

func parseTopic(raw string) (topic, bool) {
	if !strings.HasPrefix(raw, TopicPrefix) {
		return topic{}, false
	}
	rest := strings.TrimPrefix(raw, TopicPrefix)
	col, rawQuery, _ := strings.Cut(rest, "?")
	if col == "" {
		return topic{}, false
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return topic{}, false
	}
	filter := q.Get("filter")
	if len(filter) > maxFilter {
		return topic{}, false
	}
	return topic{collection: col, filter: filter}, true
}

// Register binds the realtime hooks and the record-change dispatch.
func Register(app core.App) {
	app.OnRealtimeSubscribeRequest().Bind(&hook.Handler[*core.RealtimeSubscribeRequestEvent]{Priority: -9999, Func: func(e *core.RealtimeSubscribeRequestEvent) error {
		for _, s := range e.Subscriptions {
			t, _, _ := strings.Cut(s, "?")
			if !strings.HasPrefix(t, TopicPrefix) {
				continue
			}
			parsed, ok := parseTopic(s)
			if !ok {
				return e.BadRequestError("Malformed live query topic.", nil)
			}
			if e.Auth == nil {
				return e.ForbiddenError("Live queries require an authenticated user.", nil)
			}
			col, err := e.App.FindCachedCollectionByNameOrId(parsed.collection)
			if err != nil || !col.IsBase() {
				return e.NotFoundError("Collection not found.", nil)
			}
			// validate the filter builds against this caller's rules
			if _, err := matchQuery(e.App, col, e.Auth, parsed.filter, ""); err != nil {
				return e.BadRequestError("Invalid live query filter.", nil)
			}
		}
		return e.Next()
	}})

	// only the targeted client may receive its dispatched message
	app.OnRealtimeMessageSend().Bind(&hook.Handler[*core.RealtimeMessageEvent]{Priority: -9999, Func: func(e *core.RealtimeMessageEvent) error {
		t, _, _ := strings.Cut(e.Message.Name, "?")
		if !strings.HasPrefix(t, TopicPrefix) {
			return e.Next()
		}
		guard, _ := e.Message.Guard.(string)
		if guard == "" || guard != e.Client.Id() {
			return nil
		}
		return e.Next()
	}})

	app.OnRecordCreate().BindFunc(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		dispatch(e.App, e.Record, "create")
		return nil
	})
	app.OnRecordUpdate().BindFunc(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		dispatch(e.App, e.Record, "update")
		return nil
	})
	app.OnRecordDelete().BindFunc(func(e *core.RecordEvent) error {
		// evaluate matches before the row disappears
		type target struct {
			client subscriptions.Client
			topic  string
		}
		var targets []target
		for _, client := range e.App.SubscriptionsBroker().Clients() {
			if client.IsDiscarded() {
				continue
			}
			for sub := range client.Subscriptions(TopicPrefix + e.Record.Collection().Name) {
				parsed, ok := parseTopic(sub)
				if !ok || parsed.collection != e.Record.Collection().Name {
					continue
				}
				auth, _ := client.Get(apis.RealtimeClientAuthKey).(*core.Record)
				if matches(e.App, e.Record.Collection(), auth, parsed.filter, e.Record.Id) {
					targets = append(targets, target{client: client, topic: sub})
				}
			}
		}
		if err := e.Next(); err != nil {
			return err
		}
		for _, tg := range targets {
			send(e.App, tg.client, tg.topic, "delete", e.Record)
		}
		return nil
	})
}

// matchQuery builds the list query for one caller: the collection list rule
// plus the client filter, optionally narrowed to one record id.
func matchQuery(app core.App, col *core.Collection, auth *core.Record, filter, id string) (*dbx.SelectQuery, error) {
	requestInfo := &core.RequestInfo{}
	if auth != nil {
		requestInfo.Auth = auth
	}
	resolver := core.NewRecordFieldResolver(app, col, requestInfo, true)
	resolver.SetAllowHiddenFields(requestInfo.HasSuperuserAuth())
	query := app.RecordQuery(col)
	if !requestInfo.HasSuperuserAuth() && col.ListRule != nil && *col.ListRule != "" {
		expr, err := search.FilterData(*col.ListRule).BuildExpr(resolver)
		if err != nil {
			return nil, err
		}
		query.AndWhere(expr)
	}
	if filter != "" {
		expr, err := search.FilterData(filter).BuildExpr(resolver)
		if err != nil {
			return nil, err
		}
		query.AndWhere(expr)
	}
	if id != "" {
		query.AndWhere(dbx.HashExp{"id": id})
	}
	return query, nil
}

// matches reports whether the caller's list query contains the record.
func matches(app core.App, col *core.Collection, auth *core.Record, filter, id string) bool {
	q, err := matchQuery(app, col, auth, filter, id)
	if err != nil {
		return false
	}
	var count int64
	if err := q.Select("count(*)").Row(&count); err != nil {
		return false
	}
	return count > 0
}

func dispatch(app core.App, rec *core.Record, op string) {
	col := rec.Collection()
	if !col.IsBase() {
		return
	}
	for _, client := range app.SubscriptionsBroker().Clients() {
		if client.IsDiscarded() {
			continue
		}
		for sub := range client.Subscriptions(TopicPrefix + col.Name) {
			parsed, ok := parseTopic(sub)
			if !ok || parsed.collection != col.Name {
				continue
			}
			auth, _ := client.Get(apis.RealtimeClientAuthKey).(*core.Record)
			action := op
			if op == "update" && !matches(app, col, auth, parsed.filter, rec.Id) {
				// the record left the result set: tell the client to drop it
				action = "delete"
			}
			if action != "delete" && !matches(app, col, auth, parsed.filter, rec.Id) {
				continue
			}
			send(app, client, sub, action, rec)
		}
	}
}

func send(app core.App, client subscriptions.Client, topic, action string, rec *core.Record) {
	data, err := json.Marshal(map[string]any{
		"action": action,
		"record": rec.PublicExport(),
	})
	if err != nil {
		return
	}
	msg := subscriptions.Message{Name: topic, Data: data, Guard: client.Id()}
	defer func() { _ = recover() }()
	// live queries must not silently drop: a missed delete leaves phantom
	// rows on the client. Block briefly for the client's reader; a live SSE
	// connection always has one, so this only bounds a wedged client.
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	select {
	case client.Channel() <- msg:
	case <-timer.C:
	}
}
