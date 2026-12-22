// Package ttl deletes records automatically once a chosen date field on the
// collection is in the past: sessions, one-time codes, temporary shares and
// similar data clean themselves up without a cron job in app code. Rules are
// managed in Studio and sweep every minute.
package ttl

import (
	"errors"
	"net/http"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

// Base is the URL prefix of the TTL routes.
const Base = "/api/novabase/ttl"

const table = "_nb_ttl_rules"

var errInput = errors.New("invalid TTL rule")

// Rule expires one collection's records by one date field.
type Rule struct {
	Collection string `db:"collection" json:"collection"`
	Field      string `db:"field" json:"field"`
	Created    int64  `db:"created" json:"createdMs"`
}

// Register binds the rules table, the admin API and the minute sweep.
func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_ttl_rules (
   collection TEXT NOT NULL,field TEXT NOT NULL,created INTEGER NOT NULL,
   PRIMARY KEY(collection,field));`).Execute()
		return err
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET(Base+"/rules", listRules).Bind(apis.RequireSuperuserAuth())
		e.Router.PUT(Base+"/rules", putRule).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		e.Router.DELETE(Base+"/rules", deleteRule).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		e.Router.POST(Base+"/sweep", sweepHTTP).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})
	app.Store().Set(quietSweep, core.QuietDataCron(app, false, "novabase-ttl-sweep", "* * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_ttl_rules)`, func() { Sweep(app) }))
}

// Sweep deletes expired records for every rule and reports per-rule counts.
func Sweep(app core.App) map[string]int {
	out := map[string]int{}
	rules := Rules(app)
	now := time.Now().UTC().Format("2006-01-02 15:04:05.000Z")
	for _, r := range rules {
		col, err := app.FindCachedCollectionByNameOrId(r.Collection)
		if err != nil {
			continue
		}
		// col.Name and r.Field are validated identifiers: the collection
		// exists and the rule was accepted only for one of its date fields
		result, err := app.DB().NewQuery("DELETE FROM " + col.Name + " WHERE " + r.Field + " != '' AND " + r.Field + " < {:now}").
			Bind(dbx.Params{"now": now}).Execute()
		if err != nil {
			continue
		}
		if n, _ := result.RowsAffected(); n > 0 {
			out[r.Collection+":"+r.Field] = int(n)
		}
	}
	return out
}

// Rules returns the current rules.
func Rules(app core.App) []Rule {
	rows := []Rule{}
	_ = app.DB().NewQuery("SELECT collection,field,created FROM " + table + " ORDER BY collection,field").All(&rows)
	return rows
}

// validateRule checks the collection exists and the field is a date field.
func validateRule(app core.App, collection, field string) error {
	col, err := app.FindCachedCollectionByNameOrId(collection)
	if err != nil || col.Name == core.CollectionNameSuperusers {
		return errInput
	}
	f := col.Fields.GetByName(field)
	if f == nil || f.Type() != "date" {
		return errInput
	}
	return nil
}

func listRules(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(200, map[string]any{"items": Rules(e.App)})
}

type ruleInput struct {
	Collection string `json:"collection"`
	Field      string `json:"field"`
}

func putRule(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var in ruleInput
	if e.BindBody(&in) != nil || in.Collection == "" || in.Field == "" {
		return e.BadRequestError("Pass a collection and a date field.", nil)
	}
	if err := validateRule(e.App, in.Collection, in.Field); err != nil {
		return e.BadRequestError("The collection must exist and the field must be a date field.", nil)
	}
	p := dbx.Params{"c": in.Collection, "f": in.Field, "now": time.Now().UnixMilli()}
	if _, err := e.App.DB().NewQuery("INSERT OR IGNORE INTO " + table + "(collection,field,created) VALUES({:c},{:f},{:now})").Bind(p).Execute(); err != nil {
		return e.InternalServerError("Could not save the rule.", nil)
	}
	wakeSweep(e.App)
	// sweep right away so an expired backlog clears immediately
	removed := Sweep(e.App)
	return e.JSON(http.StatusCreated, map[string]any{"saved": true, "swept": removed})
}

func deleteRule(e *core.RequestEvent) error {
	var in ruleInput
	if e.BindBody(&in) != nil || in.Collection == "" || in.Field == "" {
		return e.BadRequestError("Pass a collection and a field.", nil)
	}
	result, err := e.App.DB().NewQuery("DELETE FROM " + table + " WHERE collection={:c} AND field={:f}").Bind(dbx.Params{"c": in.Collection, "f": in.Field}).Execute()
	if err != nil {
		return e.InternalServerError("Could not delete the rule.", nil)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return e.NotFoundError("Rule not found.", nil)
	}
	wakeSweep(e.App)
	return e.NoContent(http.StatusNoContent)
}

func sweepHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(200, map[string]any{"swept": Sweep(e.App)})
}

const quietSweep = "ttl.quiet.sweep"

func wakeSweep(app core.App) {
	if wake, ok := app.Store().Get(quietSweep).(func()); ok {
		wake()
	}
}
