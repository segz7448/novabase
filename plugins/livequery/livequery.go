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
	invalidate bool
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
	return topic{collection: col, filter: filter, invalidate: q.Get("invalidate") == "1"}, true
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
		if guard == "" || guard != e.Client.Id() || !e.Client.HasSubscription(e.Message.Name) || e.Client.Get(apis.RealtimeClientAuthKey) == nil {
			return nil
		}
		return e.Next()
	}})

	app.OnRecordAfterCreateSuccess().BindFunc(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		notify(e.App, e.Record, "create", nil)
		return nil
	})
	for _, op := range []string{"update", "delete"} {
		h := app.OnRecordUpdate()
		if op == "delete" {
			h = app.OnRecordDelete()
		}
		h.BindFunc(func(e *core.RecordEvent) error {
			before := matchingTargets(e.App, e.Record)
			if err := e.Next(); err != nil {
				return err
			}
			rec := e.Record.Fresh()
			if tx := e.App.TxInfo(); tx != nil {
				tx.OnComplete(func(txErr error) error {
					if txErr == nil {
						notify(app, rec, op, before)
					}
					return nil
				})
			} else {
				notify(e.App, rec, op, before)
			}
			return nil
		})
	}
}

// matchQuery builds the list query for one caller: the collection list rule
// plus the client filter, optionally narrowed to one record id.
func matchQuery(app core.App, col *core.Collection, auth *core.Record, filter, id string) (*dbx.SelectQuery, error) {
	if auth == nil || (col.ListRule == nil && !auth.IsSuperuser()) {
		return nil, errInput
	}
	requestInfo := &core.RequestInfo{Auth: auth, Method: "GET", Context: core.RequestInfoContextDefault}
	resolver := core.NewRecordFieldResolver(app, col, requestInfo, true)
	query := app.RecordQuery(col)
	if !auth.IsSuperuser() && *col.ListRule != "" {
		expr, err := search.FilterData(*col.ListRule).BuildExpr(resolver)
		if err != nil {
			return nil, err
		}
		query.AndWhere(expr)
	}
	resolver.SetAllowHiddenFields(auth.IsSuperuser())
	if filter != "" {
		if !auth.IsSuperuser() && (strings.Contains(filter, "@request.") || strings.Contains(filter, "@collection.")) {
			return nil, errInput
		}
		expr, err := search.FilterData(filter).BuildExpr(resolver)
		if err != nil {
			return nil, err
		}
		query.AndWhere(expr)
	}
	if id != "" {
		query.AndWhere(dbx.HashExp{col.Name + ".id": id})
	}
	if err := resolver.UpdateQuery(query); err != nil {
		return nil, err
	}
	return query, nil
}

// matchingRecord loads an authorized row in the same query that checks access.
func matchingRecord(app core.App, col *core.Collection, auth *core.Record, filter, id string) (*core.Record, error) {
	q, err := matchQuery(app, col, auth, filter, id)
	if err != nil {
		return nil, err
	}
	record := core.NewRecord(col)
	if err := q.Limit(1).One(record); err != nil {
		return nil, err
	}
	return record, nil
}

type target struct {
	clientID     string
	topic        string
	collectionID string
	recordID     string
	invalidate   bool
}

func eachTarget(app core.App, rec *core.Record, fn func(target, subscriptions.Client, *core.Record, string)) {
	col := rec.Collection()
	if !col.IsBase() {
		return
	}
	for _, client := range app.SubscriptionsBroker().Clients() {
		if client.IsDiscarded() {
			continue
		}
		auth, _ := client.Get(apis.RealtimeClientAuthKey).(*core.Record)
		if auth == nil {
			continue
		}
		subs := client.Subscriptions(TopicPrefix+col.Name, TopicPrefix+col.Id)
		for sub := range subs {
			parsed, ok := parseTopic(sub)
			if ok && (parsed.collection == col.Name || parsed.collection == col.Id) {
				fn(target{client.Id(), sub, auth.Collection().Id, auth.Id, parsed.invalidate}, client, auth, parsed.filter)
			}
		}
	}
}

func matchingTargets(app core.App, rec *core.Record) map[target]bool {
	out := map[target]bool{}
	eachTarget(app, rec, func(t target, _ subscriptions.Client, auth *core.Record, filter string) {
		if _, err := matchingRecord(app, rec.Collection(), auth, filter, rec.Id); err == nil {
			out[t] = true
		}
	})
	return out
}

func notify(app core.App, rec *core.Record, op string, before map[target]bool) {
	col, err := app.FindCachedCollectionByNameOrId(rec.Collection().Id)
	if err != nil {
		return
	}
	eachTarget(app, rec, func(t target, client subscriptions.Client, auth *core.Record, filter string) {
		var clean *core.Record
		if op != "delete" {
			clean, _ = matchingRecord(app, col, auth, filter, rec.Id)
		}
		if t.invalidate {
			if clean != nil || before[t] {
				subscriptions.TrySend(client, subscriptions.Message{Name: t.topic, Data: []byte(`{"action":"invalidate"}`), Guard: client.Id()})
			}
			return
		}
		if clean != nil {
			info := &core.RequestInfo{Auth: auth, Method: "GET"}
			if info.HasSuperuserAuth() {
				clean.Unhide(col.Fields.FieldNames()...)
			}
			if err := app.OnRecordEnrich().Trigger(&core.RecordEnrichEvent{App: app, RequestInfo: info, Record: clean}); err == nil {
				send(client, t.topic, op, clean.PublicExport())
			}
		} else if before[t] {
			send(client, t.topic, "delete", map[string]any{"id": rec.Id})
		}
	})
}

func send(client subscriptions.Client, topic, action string, dataRecord map[string]any) {
	data, err := json.Marshal(map[string]any{"action": action, "record": dataRecord})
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
