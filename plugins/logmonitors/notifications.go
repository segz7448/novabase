package logmonitors

import (
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/queues"
	"github.com/segz7448/novabase/tools/types"
)

const (
	deliveryTable  = "_nb_monitor_notifications"
	keepDeliveries = 7 * 24 * time.Hour
)

var queueName = regexp.MustCompile(`^monitor-notify[.][a-zA-Z0-9_.-]{1,49}$`)

type notification struct {
	ID          string `json:"id" db:"id"`
	MonitorID   string `json:"monitorId" db:"monitor_id"`
	MonitorName string `json:"monitorName" db:"monitor_name"`
	Transition  string `json:"transition" db:"transition"`
	Created     string `json:"created" db:"created"`
	Queue       string `json:"queue,omitempty" db:"queue"`
	JobID       string `json:"jobId,omitempty" db:"job_id"`
	Status      string `json:"status" db:"status"`
	Attempts    int    `json:"attempts" db:"attempts"`
	Updated     string `json:"updated,omitempty" db:"updated"`
}

func ensureNotificationHistory(app core.App) error {
	return app.RunInTransaction(func(tx core.App) error {
		c, err := tx.FindCollectionByNameOrId(Collection)
		if err != nil {
			return err
		}
		if c.Fields.GetByName("notification_queue") == nil {
			c.Fields.Add(&core.TextField{Name: "notification_queue", Max: 64, Pattern: queueName.String()})
			if err := tx.Save(c); err != nil {
				return err
			}
		}
		_, err = tx.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_monitor_notifications (
			id TEXT PRIMARY KEY, monitor_id TEXT NOT NULL, monitor_name TEXT NOT NULL,
			transition TEXT NOT NULL, queue TEXT NOT NULL, job_id TEXT NOT NULL,
			status TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0,
			updated TEXT NOT NULL DEFAULT '', created TEXT NOT NULL);
			CREATE INDEX IF NOT EXISTS idx_nb_monitor_notification_created ON _nb_monitor_notifications(created);
			CREATE INDEX IF NOT EXISTS idx_nb_monitor_notification_job ON _nb_monitor_notifications(job_id) WHERE job_id <> '';`).Execute()
		if err != nil {
			return err
		}
		// Snapshot job status changes into history so deleting completed jobs does
		// not erase the final result. Unconfigured monitors do not need queues.
		if _, err := tx.FindCollectionByNameOrId(queues.JobsCollection); errors.Is(err, sql.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		_, err = tx.DB().NewQuery(`CREATE TRIGGER IF NOT EXISTS nb_monitor_job_status
		AFTER UPDATE OF status, attempts ON _nb_jobs WHEN NEW.status != OLD.status OR NEW.attempts != OLD.attempts
		BEGIN UPDATE _nb_monitor_notifications SET status=NEW.status, attempts=NEW.attempts, updated=NEW.updated
		WHERE job_id=NEW.id AND job_id <> ''; END;
		CREATE TRIGGER IF NOT EXISTS nb_monitor_job_deleted AFTER DELETE ON _nb_jobs
		WHEN OLD.status NOT IN ('done', 'dead')
		BEGIN UPDATE _nb_monitor_notifications SET status='unavailable' WHERE job_id=OLD.id AND job_id <> ''; END;`).Execute()
		return err
	})
}

func validateNotificationQueue(e *core.RecordEvent) error {
	name := e.Record.GetString("notification_queue")
	if name != "" {
		c, err := e.App.FindFirstRecordByData(queues.QueuesCollection, "name", name)
		if err != nil || !validQueue(c) {
			return validation.Errors{"notification_queue": validation.NewError("validation_notification_queue", "Choose an existing dedicated monitor-notify.* queue with a valid handler, or leave it blank.")}
		}
	}
	return e.Next()
}

func validQueue(c *core.Record) bool {
	if c == nil || !queueName.MatchString(c.GetString("name")) {
		return false
	}
	switch c.GetString("handler_type") {
	case "pull":
		return true
	case "function", "webhook":
		return c.GetString("target") != ""
	default:
		return false
	}
}

func recordNotification(tx core.App, r *core.Record, transition string, now time.Time) error {
	id := core.GenerateDefaultRandomId()
	name, jobID, status := r.GetString("notification_queue"), "", "not_configured"
	at := now.UTC().Format(types.DefaultDateLayout)
	if name != "" {
		var queue *core.Record
		var err error
		queue, err = tx.FindFirstRecordByData(queues.QueuesCollection, "name", name)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !validQueue(queue) {
			status = "queue_unavailable"
		} else {
			job, err := queues.EnqueueConfigured(tx, queue, map[string]any{
				"notificationId": id, "monitorId": r.Id, "monitorName": r.GetString("name"),
				"transition": transition, "occurredAt": at,
				"metric": r.GetString("metric"), "value": r.GetFloat("last_value"),
				"threshold": r.GetFloat("threshold"), "requests": r.GetInt("last_requests"),
				"clientApp": r.GetString("client_app"), "clientRelease": r.GetString("client_version"),
			}, queues.Options{})
			if err != nil {
				return err
			}
			jobID, status = job.Id, "pending"
		}
	}
	_, err := tx.DB().Insert(deliveryTable, dbx.Params{
		"id": id, "monitor_id": r.Id, "monitor_name": r.GetString("name"),
		"transition": transition, "queue": name, "job_id": jobID, "status": status, "created": at,
	}).Execute()
	return err
}

func pruneNotificationHistory(app core.App, now time.Time) error {
	_, err := app.DB().Delete(deliveryTable, dbx.NewExp("created < {:cutoff}", dbx.Params{
		"cutoff": now.Add(-keepDeliveries).UTC().Format(types.DefaultDateLayout),
	})).Execute()
	return err
}

func (p *plugin) historyHTTP(e *core.RequestEvent) error {
	cutoff := time.Now().Add(-keepDeliveries).UTC().Format(types.DefaultDateLayout)
	rows := []notification{}
	query := `SELECT id, monitor_id, monitor_name, transition, created, queue, job_id, status, attempts, updated
		FROM _nb_monitor_notifications WHERE created >= {:cutoff} ORDER BY created DESC, rowid DESC LIMIT 50`
	if err := e.App.DB().NewQuery(query).Bind(dbx.Params{"cutoff": cutoff}).All(&rows); err != nil {
		return e.InternalServerError("Could not load notification history.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"notifications": rows})
}
