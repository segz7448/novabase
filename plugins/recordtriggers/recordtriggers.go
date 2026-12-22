// Package recordtriggers binds committed application record events to local jobs.
package recordtriggers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/functions"
	"github.com/segz7448/novabase/plugins/queues"
	"github.com/segz7448/novabase/plugins/requesttrace"
	"github.com/segz7448/novabase/plugins/workflows"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/security"
)

const queueName = "__nb_internal.record_trigger"
const Base = "/api/novabase/record-triggers"

var namePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type binding struct {
	Config     string          `db:"config" json:"-"`
	ID         string          `db:"id" json:"id"`
	Collection string          `db:"collection" json:"collection"`
	Event      string          `db:"event" json:"event"`
	Field      string          `db:"field" json:"field"`
	Equals     string          `db:"equals_value" json:"equals"`
	Became     bool            `db:"became" json:"became"`
	Function   string          `db:"function_name" json:"function"`
	Definition string          `db:"workflow" json:"-"`
	Workflow   json.RawMessage `db:"-" json:"workflow,omitempty"`
	Enabled    bool            `db:"enabled" json:"enabled"`
	Attempts   int             `db:"attempts" json:"maxAttempts"`
}

type invocation struct {
	Rule       string `json:"bindingId"`
	Config     string `json:"config"`
	Event      string `json:"event"`
	Collection string `json:"collection"`
	RecordID   string `json:"recordId"`
	At         int64  `json:"committedEventMs"`
	RunID      string `json:"runId"`
}

func Register(app core.App) error {
	if err := queues.RegisterInternal(app, queues.InternalQueue{Name: queueName, Timeout: time.Minute, Handler: func(ctx context.Context, job *core.Record) (any, error) { return deliver(ctx, app, job) }}); err != nil {
		return err
	}
	core.EnableAtomicRecordWrites(app)
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := e.App.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_record_triggers(id TEXT PRIMARY KEY,collection TEXT NOT NULL,event TEXT NOT NULL,field TEXT NOT NULL,equals_value TEXT NOT NULL,became INTEGER NOT NULL,function_name TEXT NOT NULL,workflow TEXT NOT NULL,enabled INTEGER NOT NULL,attempts INTEGER NOT NULL,config TEXT NOT NULL);
   CREATE INDEX IF NOT EXISTS _nb_record_trigger_lookup ON _nb_record_triggers(collection,event,enabled);
   CREATE TABLE IF NOT EXISTS _nb_record_trigger_history(job TEXT NOT NULL, attempt INTEGER NOT NULL, binding TEXT NOT NULL, at INTEGER NOT NULL, outcome TEXT NOT NULL, PRIMARY KEY(job,attempt));
   CREATE INDEX IF NOT EXISTS _nb_record_trigger_history_at ON _nb_record_trigger_history(at);`).Execute()
		return err
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		g := e.Router.Group(Base).Bind(apis.RequireSuperuserAuth())
		g.GET("", list)
		g.PUT("/{id}", put).Bind(apis.BodyLimit(48 << 10))
		g.GET("/history", history)
		return e.Next()
	})
	app.Store().Set("recordtriggers.quiet.retention", core.QuietDataCron(app, false, "__nbLocalTriggerHistory__", "32 * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_record_trigger_history)`, func() {
		if _, err := app.DB().NewQuery(`DELETE FROM _nb_record_trigger_history WHERE at < {:cut}`).Bind(dbx.Params{"cut": time.Now().Add(-30 * 24 * time.Hour).UnixMilli()}).Execute(); err != nil {
			app.Logger().Warn("Record trigger history cleanup failed", "error", err)
		}
	}))
	for _, event := range []struct {
		kind string
		h    *hook.TaggedHook[*core.RecordEvent]
	}{{"create", app.OnRecordCreateExecute()}, {"update", app.OnRecordUpdateExecute()}, {"delete", app.OnRecordDeleteExecute()}} {
		event.h.Bind(&hook.Handler[*core.RecordEvent]{Priority: -85, Func: func(e *core.RecordEvent) error {
			if err := e.Next(); err != nil {
				return err
			}
			if !core.AtomicRecordEligible(e.Record) || !e.Record.Collection().IsBase() {
				return nil
			}
			rows := []binding{}
			if err := e.App.DB().NewQuery(`SELECT * FROM _nb_record_triggers WHERE collection={:c} AND event={:e} AND enabled=1 ORDER BY id`).Bind(dbx.Params{"c": e.Record.Collection().Id, "e": event.kind}).All(&rows); err != nil {
				return err
			}
			for _, r := range rows {
				if r.Field != "" {
					field := e.Record.Collection().Fields.GetByName(r.Field)
					if field == nil || field.GetHidden() || field.GetSystem() {
						continue
					}
					if e.Record.GetString(r.Field) != r.Equals || (r.Became && e.Record.Original().GetString(r.Field) == r.Equals) {
						continue
					}
				}
				_, err := queues.EnqueueInternal(e.App, queueName, invocation{Rule: r.ID, Config: r.Config, Event: event.kind, Collection: e.Record.Collection().Id, RecordID: e.Record.Id, At: time.Now().UnixMilli(), RunID: security.RandomString(24)}, queues.Options{MaxAttempts: r.Attempts, Trace: requesttrace.TokenFrom(e.Context)})
				if err != nil {
					return err
				}
			}
			return nil
		}})
	}
	return nil
}

func put(e *core.RequestEvent) error {
	var b binding
	if e.BindBody(&b) != nil {
		return e.BadRequestError("Invalid binding.", nil)
	}
	b.ID = e.Request.PathValue("id")
	if b.Attempts == 0 {
		b.Attempts = 5
	}
	if !namePattern.MatchString(b.ID) || (b.Event != "create" && b.Event != "update" && b.Event != "delete") || b.Attempts < 1 || b.Attempts > 10 || len(b.Equals) > 1024 || (b.Became && (b.Event != "update" || b.Field == "")) {
		return e.BadRequestError("Invalid trigger event, condition or retry limit.", nil)
	}
	c, err := e.App.FindCachedCollectionByNameOrId(b.Collection)
	if err != nil || !c.IsBase() || c.System || strings.HasPrefix(c.Name, "_nb_") {
		return e.BadRequestError("Choose a base application collection.", nil)
	}
	b.Collection = c.Id
	if b.Field != "" {
		f := c.Fields.GetByName(b.Field)
		if f == nil || f.GetHidden() || f.GetSystem() {
			return e.BadRequestError("Choose a visible application field.", nil)
		}
		switch f.Type() {
		case "text", "bool", "number", "select", "date":
		default:
			return e.BadRequestError("Choose a scalar field.", nil)
		}
	}
	if (b.Function == "" && !workflows.ValidateTriggeredDefinition(b.Workflow)) || (b.Function != "" && (!namePattern.MatchString(b.Function) || len(b.Workflow) > 0)) {
		return e.BadRequestError("Supply exactly one local function or valid workflow.", nil)
	}
	args := dbx.Params{"i": b.ID, "c": b.Collection, "e": b.Event, "f": b.Field, "x": b.Equals, "b": b.Became, "n": b.Function, "w": string(b.Workflow), "on": b.Enabled, "a": b.Attempts, "rev": security.RandomString(24)}
	err = e.App.RunInTransaction(func(tx core.App) error {
		var n int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_record_triggers WHERE id!={:i}`).Bind(args).Row(&n); err != nil {
			return err
		}
		if n >= 50 {
			return e.BadRequestError("At most 50 record triggers are allowed.", nil)
		}
		_, err := tx.DB().NewQuery(`INSERT INTO _nb_record_triggers VALUES({:i},{:c},{:e},{:f},{:x},{:b},{:n},{:w},{:on},{:a},{:rev}) ON CONFLICT(id) DO UPDATE SET collection=excluded.collection,event=excluded.event,field=excluded.field,equals_value=excluded.equals_value,became=excluded.became,function_name=excluded.function_name,workflow=excluded.workflow,enabled=excluded.enabled,attempts=excluded.attempts,config=excluded.config`).Bind(args).Execute()
		return err
	})
	if err != nil {
		return err
	}
	return e.JSON(200, b)
}
func list(e *core.RequestEvent) error {
	rows := []binding{}
	if err := e.App.DB().NewQuery(`SELECT id,collection,event,field,equals_value,became,function_name,workflow,enabled,attempts FROM _nb_record_triggers ORDER BY id`).All(&rows); err != nil {
		return err
	}
	for i := range rows {
		if rows[i].Definition != "" {
			rows[i].Workflow = json.RawMessage(rows[i].Definition)
		}
	}
	return e.JSON(200, map[string]any{"items": rows})
}
func history(e *core.RequestEvent) error {
	rows := []struct {
		Job     string `db:"job" json:"eventId"`
		Attempt int    `db:"attempt" json:"attempt"`
		Binding string `db:"binding" json:"bindingId"`
		At      int64  `db:"at" json:"atMs"`
		Outcome string `db:"outcome" json:"outcome"`
	}{}
	if err := e.App.DB().NewQuery(`SELECT * FROM _nb_record_trigger_history ORDER BY at DESC,job DESC,attempt DESC LIMIT 100`).All(&rows); err != nil {
		return err
	}
	return e.JSON(200, map[string]any{"items": rows})
}

func deliver(ctx context.Context, app core.App, job *core.Record) (any, error) {
	var x invocation
	if err := json.Unmarshal([]byte(job.GetString("payload")), &x); err != nil {
		return nil, errors.New("invalid local trigger payload")
	}
	args := dbx.Params{"job": job.Id, "n": job.GetInt("attempts"), "binding": x.Rule, "at": time.Now().UnixMilli()}
	if _, err := app.DB().NewQuery(`INSERT INTO _nb_record_trigger_history VALUES({:job},{:n},{:binding},{:at},'running') ON CONFLICT(job,attempt) DO NOTHING`).Bind(args).Execute(); err != nil {
		return nil, err
	}
	if wake, ok := app.Store().Get("recordtriggers.quiet.retention").(func()); ok {
		wake()
	}
	var b binding
	err := app.DB().NewQuery(`SELECT function_name,workflow FROM _nb_record_triggers WHERE id={:id} AND config={:config} AND enabled=1`).Bind(dbx.Params{"id": x.Rule, "config": x.Config}).One(&b)
	outcome := "delivered"
	if errors.Is(err, sql.ErrNoRows) {
		outcome = "disabled-or-changed"
		err = nil
	} else if err == nil {
		payload := map[string]any{"eventId": job.Id, "bindingId": x.Rule, "event": x.Event, "collectionId": x.Collection, "recordId": x.RecordID, "eventMs": x.At}
		if b.Function != "" {
			_, err = functions.InvokeCheckedWithContext(ctx, app, b.Function, payload)
		} else {
			_, err = workflows.StartRecordTrigger(app, job.Id, x.RunID, json.RawMessage(b.Definition), payload)
		}
	}
	if err != nil {
		outcome = "failed"
		if job.GetInt("attempts") < job.GetInt("max_attempts") {
			outcome = "retry"
		}
	}
	args["out"] = outcome
	if _, writeErr := app.DB().NewQuery(`UPDATE _nb_record_trigger_history SET outcome={:out} WHERE job={:job} AND attempt={:n}`).Bind(args).Execute(); writeErr != nil {
		return nil, writeErr
	}
	if err != nil {
		return nil, fmt.Errorf("local trigger attempt %d failed", job.GetInt("attempts"))
	}
	return map[string]any{"outcome": outcome, "eventId": job.Id}, nil
}
