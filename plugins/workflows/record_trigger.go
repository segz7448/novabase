package workflows

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/security"
)

// ValidateTriggeredDefinition uses the same requirements as a manually started run.
func ValidateTriggeredDefinition(raw json.RawMessage) bool {
	var d definition
	return json.Unmarshal(raw, &d) == nil && d.validate()
}

// StartRecordTrigger creates the run and a permanent event receipt in one
// transaction. Workflow retention cannot cause a queue replay to create a new run.
func StartRecordTrigger(app core.App, eventID, runID string, raw json.RawMessage, event any) (string, error) {
	var d definition
	if json.Unmarshal(raw, &d) != nil || !d.validate() || !idPattern.MatchString(runID) {
		return "", errors.New("invalid triggered workflow")
	}
	input, err := json.Marshal(map[string]any{"event": event, "configuredInput": d.Input})
	if err != nil || len(input) > maxOutput {
		return "", errors.New("triggered workflow input is too large")
	}
	d.Input = input
	serial, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	now := time.Now().UnixMilli()
	err = app.RunInTransaction(func(tx core.App) error {
		args := dbx.Params{"event": eventID, "id": runID, "name": d.Name, "steps": len(d.Steps), "now": now, "version": security.RandomString(24), "definition": string(serial)}
		var prior string
		err := tx.DB().NewQuery(`SELECT run FROM _nb_workflow_trigger_receipts WHERE event={:event}`).Bind(args).Row(&prior)
		if err == nil {
			runID = prior
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var n int
		if err = tx.DB().NewQuery(`SELECT count(*) FROM _nb_workflow_runs WHERE state NOT IN ('completed','failed','cancelled','rejected')`).Row(&n); err != nil {
			return err
		}
		if n >= maxActive {
			return errCapacity
		}
		if _, err = tx.DB().NewQuery(`INSERT INTO _nb_workflow_runs VALUES ({:id},{:name},'ready',0,{:steps},0,{:now},{:now},{:now},'record-trigger','',{:version},{:definition})`).Bind(args).Execute(); err != nil {
			return err
		}
		if _, err = tx.DB().NewQuery(`INSERT INTO _nb_workflow_trigger_receipts VALUES ({:event},{:id})`).Bind(args).Execute(); err != nil {
			return err
		}
		return logStep(tx, runRow{ID: runID}, "started", "record-trigger", eventID)
	})
	if err == nil {
		if info := app.TxInfo(); info != nil {
			info.OnComplete(func(err error) error {
				if err == nil {
					signal(app)
				}
				return nil
			})
		} else {
			signal(app)
		}
	}
	return runID, err
}
