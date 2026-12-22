// Package logmonitors evaluates request-log thresholds in the running instance.
package logmonitors

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/types"
)

const (
	Collection       = "_nb_log_monitors"
	countMetric      = "http_5xx_count"
	rateMetric       = "http_5xx_rate_pct"
	crashMetric      = "client_crash_count"
	regressionMetric = "client_crash_regressions"
	maxMonitors      = 25
	settleDelay      = 5 * time.Second // do not evaluate the youngest request rows while log writes settle
)

var errDisabled = errors.New("request log retention is disabled")

type plugin struct {
	app core.App
	mu  sync.Mutex
}

type totals struct {
	Requests int `db:"requests"`
	Errors   int `db:"errors"`
}

// MustRegister adds monitor configuration, evaluation and the built-in schedule.
func MustRegister(app core.App) {
	p := &plugin{app: app}
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if err := ensure(e.App); err != nil {
			return err
		}
		return ensureNotificationHistory(e.App)
	})
	app.OnRecordValidate(Collection).BindFunc(func(e *core.RecordEvent) error {
		if e.Record.GetString("metric") == rateMetric && e.Record.GetFloat("threshold") > 100 {
			return validation.Errors{"threshold": validation.NewError("validation_rate_range", "A percentage threshold cannot exceed 100.")}
		}
		if isCrash(e.Record.GetString("metric")) && (e.Record.GetString("client_app") == "" || e.Record.GetString("client_version") == "") {
			return validation.Errors{"client_version": validation.NewError("validation_release_required", "Enter both a client app and release.")}
		}
		if e.Record.GetString("metric") != rateMetric {
			threshold := e.Record.GetFloat("threshold")
			if threshold != float64(int(threshold)) {
				return validation.Errors{"threshold": validation.NewError("validation_integer_required", "A count threshold must be a whole number.")}
			}
		}
		return validateNotificationQueue(e)
	})
	app.OnRecordCreate(Collection).BindFunc(protectRuntimeFields)
	app.OnRecordUpdate(Collection).BindFunc(protectRuntimeFields)
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		admin := apis.RequireSuperuserAuth()
		e.Router.POST("/api/novabase/log-monitors/evaluate", p.evaluateHTTP).Bind(admin, apis.SkipSuccessActivityLog())
		e.Router.GET("/api/novabase/log-monitors/notifications", p.historyHTTP).Bind(admin, apis.SkipSuccessActivityLog())
		return e.Next()
	})
	wake := core.QuietDataCron(app, false, "__nbLogMonitors__", "* * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_log_monitors WHERE enabled=1)`, func() {
		if _, err := p.evaluate(time.Now()); err != nil && !errors.Is(err, errDisabled) {
			app.Logger().Error("Failed to evaluate request log monitors", "error", err.Error())
		}
	})
	if core.Quiet(app) != nil {
		changed := func(e *core.RecordEvent) error { wake(); return e.Next() }
		app.OnRecordAfterCreateSuccess(Collection).BindFunc(changed)
		app.OnRecordAfterUpdateSuccess(Collection).BindFunc(changed)
		app.OnRecordAfterDeleteSuccess(Collection).BindFunc(changed)
	}
	retention := core.QuietDataCron(app, false, "__nbMonitorNotificationCleanup__", "31 * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_monitor_notifications)`, func() {
		if err := pruneNotificationHistory(app, time.Now()); err != nil {
			app.Logger().Error("Clean up monitor notification history", "error", err.Error())
		}
	})
	app.Store().Set("logmonitors.quiet.retention", retention)
}

func ptr(v float64) *float64 { return &v }

func ensure(app core.App) error {
	_, err := app.FindCollectionByNameOrId(Collection)
	if err == nil {
		return upgradeMetrics(app)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	c := core.NewBaseCollection(Collection)
	c.System = true
	c.Fields.Add(
		&core.TextField{Name: "name", Required: true, Min: 1, Max: 80},
		&core.BoolField{Name: "enabled"},
		&core.SelectField{Name: "metric", Required: true, MaxSelect: 1, Values: []string{countMetric, rateMetric, crashMetric, regressionMetric}},
		&core.NumberField{Name: "threshold", Required: true, Min: ptr(0.01), Max: ptr(1000000)},
		&core.NumberField{Name: "window_minutes", OnlyInt: true, Required: true, Min: ptr(1), Max: ptr(60)},
		&core.NumberField{Name: "min_requests", OnlyInt: true, Min: ptr(0), Max: ptr(1000000)},
		&core.SelectField{Name: "state", MaxSelect: 1, Values: []string{"healthy", "firing", "no_data"}},
		&core.NumberField{Name: "last_value", Min: ptr(0)},
		&core.NumberField{Name: "last_requests", OnlyInt: true, Min: ptr(0)},
		&core.DateField{Name: "last_evaluated"},
		&core.DateField{Name: "state_changed"},
		&core.DateField{Name: "last_fired"},
		&core.DateField{Name: "last_recovered"},
		&core.AutodateField{Name: "created", OnCreate: true},
	)
	c.AddIndex("idx_nb_log_monitors_name", true, "name", "")
	if err := app.Save(c); err != nil {
		return err
	}
	return upgradeMetrics(app)
}

func isCrash(metric string) bool { return metric == crashMetric || metric == regressionMetric }

func upgradeMetrics(app core.App) error {
	if err := app.RunInTransaction(func(tx core.App) error {
		c, err := tx.FindCollectionByNameOrId(Collection)
		if err != nil {
			return err
		}
		if c.Fields.GetByName("client_app") != nil {
			return nil
		}
		c.Fields.GetByName("metric").(*core.SelectField).Values = []string{countMetric, rateMetric, crashMetric, regressionMetric}
		c.Fields.Add(&core.TextField{Name: "client_app", Max: 80}, &core.TextField{Name: "client_version", Max: 40})
		return tx.Save(c)
	}); err != nil {
		return err
	}
	return ensureBookkeeping(app)
}

func ensureBookkeeping(app core.App) error {
	if _, err := app.AuxDB().NewQuery("CREATE INDEX IF NOT EXISTS idx_nb_monitor_log_window ON _logs (created)").Execute(); err != nil {
		return err
	}
	// Bound the number of windows evaluated at one time while allowing
	// administrators to keep disabled configurations for later.
	_, err := app.DB().NewQuery(fmt.Sprintf(`
		CREATE TRIGGER IF NOT EXISTS nb_log_monitors_capacity BEFORE INSERT ON _nb_log_monitors
		WHEN (SELECT count(*) FROM _nb_log_monitors) >= %d
		BEGIN SELECT RAISE(ABORT, 'log monitor capacity reached'); END`, maxMonitors)).Execute()
	return err
}

// Rebase on the current row when an API request edits configuration so a
// concurrent monitor evaluation is not overwritten by a stale record snapshot.
func protectRuntimeFields(e *core.RecordEvent) error {
	original := e.App
	return original.RunInTransaction(func(tx core.App) error {
		old := e.Record.Original()
		if !e.Record.IsNew() {
			var err error
			old, err = tx.FindRecordById(Collection, e.Record.Id)
			if err != nil {
				return err
			}
		}
		for _, field := range runtimeFields {
			e.Record.Set(field, old.Get(field))
		}
		e.App = tx
		defer func() { e.App = original }()
		return e.Next()
	})
}

var runtimeFields = []string{
	"state", "last_value", "last_requests", "last_evaluated", "state_changed", "last_fired", "last_recovered",
}

func (p *plugin) evaluateHTTP(e *core.RequestEvent) error {
	rows, err := p.evaluate(time.Now())
	if errors.Is(err, errDisabled) {
		return e.BadRequestError("Request log retention is disabled.", nil)
	}
	if err != nil {
		return e.InternalServerError("Log monitor evaluation failed.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"monitors": rows})
}

func (p *plugin) evaluate(now time.Time) ([]*core.Record, error) {
	if wake, ok := p.app.Store().Get("logmonitors.quiet.retention").(func()); ok {
		defer wake()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	logsOff := core.RuntimeLogDays(p.app) == 0
	records, err := p.app.FindRecordsByFilter(Collection, "enabled = true", "+id", maxMonitors+1, 0)
	if err != nil {
		return nil, err
	}
	if len(records) > maxMonitors {
		return nil, fmt.Errorf("more than %d monitors are enabled", maxMonitors)
	}
	out := make([]*core.Record, 0, len(records))
	until := now.Add(-settleDelay)
	windows := make(map[int]totals)
	for _, snapshot := range records {
		minutes := snapshot.GetInt("window_minutes")
		metric := snapshot.GetString("metric")
		var counts totals
		if isCrash(metric) {
			counts, err = p.aggregateCrashes(now, minutes, snapshot.GetString("client_app"), snapshot.GetString("client_version"), metric)
			if err != nil {
				return nil, err
			}
		} else if logsOff {
			continue
		} else if cached, ok := windows[minutes]; ok {
			counts = cached
		} else {
			counts, err = p.aggregate(until, minutes)
			if err != nil {
				return nil, err
			}
			windows[minutes] = counts
		}
		var evaluated *core.Record
		err = p.app.RunInTransaction(func(tx core.App) error {
			r, err := tx.FindRecordById(Collection, snapshot.Id)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			// A simultaneous config edit takes effect on the next tick.
			if !r.GetBool("enabled") || r.GetInt("window_minutes") != minutes || r.GetString("metric") != metric || r.GetString("client_app") != snapshot.GetString("client_app") || r.GetString("client_version") != snapshot.GetString("client_version") {
				return nil
			}
			lastFired, lastRecovered := r.GetString("last_fired"), r.GetString("last_recovered")
			apply(r, counts, now)
			if r.GetString("last_fired") != lastFired {
				if err := recordNotification(tx, r, "firing", now); err != nil {
					return err
				}
			} else if r.GetString("last_recovered") != lastRecovered {
				if err := recordNotification(tx, r, "recovered", now); err != nil {
					return err
				}
			}
			values := dbx.Params{}
			for _, field := range runtimeFields {
				values[field] = r.Get(field)
			}
			if _, err := tx.DB().Update(Collection, values, dbx.HashExp{"id": r.Id}).Execute(); err != nil {
				return err
			}
			evaluated = r
			return nil
		})
		if err != nil {
			return nil, err
		}
		if evaluated != nil {
			out = append(out, evaluated)
		}
	}
	if logsOff && len(out) == 0 {
		return nil, errDisabled
	}
	return out, nil
}

// Use complete minute buckets plus the current partial minute. The total
// window is rounded to minute boundaries, not derived from retained raw rows.
func (p *plugin) aggregateCrashes(now time.Time, minutes int, app, version, metric string) (totals, error) {
	var rows struct {
		Count       int `db:"reports"`
		Regressions int `db:"regressions"`
	}
	end := now.Unix() / 60
	err := p.app.DB().NewQuery(`SELECT COALESCE(sum(reports),0) AS reports, COALESCE(sum(regressions),0) AS regressions FROM _nb_crash_release_minutes WHERE app={:app} AND version={:version} AND minute BETWEEN {:first} AND {:last}`).Bind(dbx.Params{"app": app, "version": version, "first": end - int64(minutes) + 1, "last": end}).One(&rows)
	value := rows.Count
	if metric == regressionMetric {
		value = rows.Regressions
	}
	return totals{Errors: value}, err
}

func (p *plugin) aggregate(until time.Time, minutes int) (totals, error) {
	var counts totals
	start := until.Add(-time.Duration(minutes) * time.Minute)
	err := p.app.AuxDB().NewQuery(`
		SELECT count(*) AS requests,
			count(CASE WHEN json_extract(data, '$.status') BETWEEN 500 AND 599 THEN 1 END) AS errors
		FROM _logs
		WHERE created >= {:start} AND created < {:end}
			AND json_extract(data, '$.type') = 'request'
			AND json_extract(data, '$.status') BETWEEN 100 AND 599`).Bind(dbx.Params{
		"start": start.UTC().Format(types.DefaultDateLayout), "end": until.UTC().Format(types.DefaultDateLayout),
	}).One(&counts)
	return counts, err
}

func apply(r *core.Record, counts totals, now time.Time) {
	value := float64(counts.Errors)
	rate := r.GetString("metric") == rateMetric
	if rate && counts.Requests > 0 {
		value = value * 100 / float64(counts.Requests)
	}
	state := "healthy"
	if !isCrash(r.GetString("metric")) && (counts.Requests == 0 || counts.Requests < r.GetInt("min_requests")) {
		state = "no_data"
	} else if value >= r.GetFloat("threshold") {
		state = "firing"
	}
	previous := r.GetString("state")
	if state != previous {
		r.Set("state", state)
		r.Set("state_changed", now)
		if state == "firing" && (r.GetDateTime("last_fired").IsZero() || r.GetDateTime("last_recovered").After(r.GetDateTime("last_fired"))) {
			r.Set("last_fired", now)
		}
		if state == "healthy" && r.GetDateTime("last_fired").After(r.GetDateTime("last_recovered")) {
			r.Set("last_recovered", now)
		}
	}
	r.Set("last_value", value)
	r.Set("last_requests", counts.Requests)
	r.Set("last_evaluated", now)
}
