package broadcast

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
)

const DatabaseRoutesCollection = "_nb_broadcast_routes"

type broadcastGuard struct {
	channelID      string
	databaseChange bool
}

// DatabaseChange deliberately excludes row contents, old values, and
// authentication fields. Clients fetch records through their own API rules.
type DatabaseChange struct {
	Collection   string `json:"collection"`
	CollectionID string `json:"collectionId"`
	RecordID     string `json:"recordId"`
}

func ensureDatabaseRoutes(app core.App) error {
	if _, err := app.FindCollectionByNameOrId(DatabaseRoutesCollection); err == nil {
		return nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	channels, err := app.FindCollectionByNameOrId(ChannelsCollection)
	if err != nil {
		return err
	}
	c := core.NewBaseCollection(DatabaseRoutesCollection)
	c.System = true
	c.Fields.Add(
		&core.TextField{Name: "source_collection", Required: true, Max: 120, Help: "Stable ID of an ordinary base collection."},
		&core.RelationField{Name: "channel", Required: true, CollectionId: channels.Id, CascadeDelete: true},
		&core.SelectField{Name: "events", Required: true, MaxSelect: 3, Values: []string{"create", "update", "delete"}},
		&core.BoolField{Name: "enabled"},
	)
	c.AddIndex("idx_nb_broadcast_routes_source_channel", true, "source_collection, channel", "")
	return app.Save(c)
}

func bindDatabaseRoutes(app core.App) {
	app.OnRecordValidate(DatabaseRoutesCollection).BindFunc(func(e *core.RecordEvent) error {
		id := e.Record.GetString("source_collection")
		col, err := e.App.FindCollectionByNameOrId(id)
		if err != nil || col.Id != id || !canRouteCollection(col) {
			return errors.New("source_collection must be the ID of an ordinary base collection")
		}
		if e.Record.GetBool("enabled") {
			ch, err := e.App.FindRecordById(ChannelsCollection, e.Record.GetString("channel"))
			if err != nil || !hasRestrictedSubscribers(ch) {
				return errors.New("enabled database broadcast routes require a channel with subscription restrictions")
			}
		}
		return e.Next()
	})
	for event, source := range map[string]*hook.TaggedHook[*core.RecordEvent]{
		"create": app.OnRecordAfterCreateSuccess(),
		"update": app.OnRecordAfterUpdateSuccess(),
		"delete": app.OnRecordAfterDeleteSuccess(),
	} {
		source.Bind(&hook.Handler[*core.RecordEvent]{
			Priority: 10000,
			Func: func(e *core.RecordEvent) error {
				if err := e.Next(); err != nil {
					return err
				}
				record := e.Record
				col := record.Collection()
				if canRouteCollection(col) {
					dispatchDatabaseChange(e.App, event, DatabaseChange{col.Name, col.Id, record.Id})
				}
				return nil
			},
		})
	}
	// Protect both queued messages and long-running SSE connections when an
	// administrator revokes channel access after subscription.
	app.OnRealtimeMessageSend().Bind(&hook.Handler[*core.RealtimeMessageEvent]{
		Priority: -9999,
		Func: func(e *core.RealtimeMessageEvent) error {
			name, isBroadcast := strings.CutPrefix(e.Message.Name, TopicPrefix)
			if !isBroadcast {
				return e.Next()
			}
			ch := channel(e.App, name)
			if ch == nil || len(e.Client.Subscriptions(e.Message.Name+"?")) == 0 {
				return nil
			}
			auth, _ := e.Client.Get(apis.RealtimeClientAuthKey).(*core.Record)
			if guard, ok := e.Message.Guard.(broadcastGuard); ok && (guard.channelID != ch.Id || (guard.databaseChange && (auth == nil || !hasRestrictedSubscribers(ch)))) {
				return nil
			}
			if ok, err := allowed(e.App, ch, "subscribe_rule", auth, nil); err != nil || !ok {
				return nil
			}
			return e.Next()
		},
	})
}

func canRouteCollection(col *core.Collection) bool {
	return col != nil && col.IsBase() && !col.System && !strings.HasPrefix(col.Name, "_")
}

func hasRestrictedSubscribers(ch *core.Record) bool {
	return ch != nil && (ch.GetBool("subscribe_superuser_only") || ch.GetBool("subscribe_authenticated_only"))
}

func dispatchDatabaseChange(app core.App, event string, change DatabaseChange) {
	routes, err := app.FindAllRecords(DatabaseRoutesCollection, dbx.HashExp{"source_collection": change.CollectionID, "enabled": true})
	if err != nil {
		app.Logger().Error("Find database broadcast routes", "error", err.Error())
		return
	}
	for _, route := range routes {
		for _, configured := range route.GetStringSlice("events") {
			if configured != event {
				continue
			}
			ch, err := app.FindRecordById(ChannelsCollection, route.GetString("channel"))
			if err == nil && hasRestrictedSubscribers(ch) {
				_, err = publish(app, ch, "record."+event, change, "", "", "")
			}
			if err != nil {
				app.Logger().Error("Send database broadcast", "route", route.Id, "error", err.Error())
			}
			break
		}
	}
}

func guardDatabaseRoutePolicy(app core.App, old, current *core.Record) error {
	if hasRestrictedSubscribers(current) {
		return nil
	}
	routes, err := app.FindAllRecords(DatabaseRoutesCollection, dbx.HashExp{"channel": old.Id, "enabled": true})
	if err != nil {
		return err
	}
	if len(routes) > 0 {
		return fmt.Errorf("disable database broadcast routes before removing subscription restrictions")
	}
	if hasRestrictedSubscribers(old) {
		// Past record metadata must not become public as part of loosening a
		// subscription rule, even after the source route is disabled.
		return clearHistory(app, old.GetString("name"), current.GetString("name"))
	}
	return nil
}
