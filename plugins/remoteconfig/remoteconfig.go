// Package remoteconfig serves versioned JSON remote config to apps and runs
// A/B experiments: sticky variant assignment by visitor id, metric tracking,
// and per-variant results. Clients read published values with a visitor id;
// superusers manage everything else.
package remoteconfig

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/subscriptions"
)

// Base is the URL prefix of the remote config routes.
const Base = "/api/novabase/rc"
const configTopic = "novabase-rc/"

var (
	nameShape = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)
	didShape  = regexp.MustCompile(`^[A-Za-z0-9_.:-]{8,80}$`)
	errInput  = errors.New("invalid remote config request")
)

// Variant is one arm of an experiment.
type Variant struct {
	Key     string          `json:"key"`
	Weight  int             `json:"weight"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Experiment is one A/B test over sticky visitor buckets.
type Experiment struct {
	Name     string          `db:"name" json:"name"`
	Variants json.RawMessage `db:"-" json:"variants"`
	rawVar   string
	Status   string `db:"status" json:"status"` // draft | running | paused | done
	Created  int64  `db:"created" json:"createdMs"`
}

// Register binds the tables and routes.
func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_rc_configs (
   name TEXT PRIMARY KEY,value TEXT NOT NULL,version INTEGER NOT NULL DEFAULT 1,updated INTEGER NOT NULL);
   CREATE TABLE IF NOT EXISTS _nb_rc_versions (
   name TEXT NOT NULL,version INTEGER NOT NULL,value TEXT NOT NULL,created INTEGER NOT NULL,
   PRIMARY KEY(name,version));
   CREATE TABLE IF NOT EXISTS _nb_rc_experiments (
   name TEXT PRIMARY KEY,variants TEXT NOT NULL,status TEXT NOT NULL DEFAULT 'draft',created INTEGER NOT NULL);
   CREATE TABLE IF NOT EXISTS _nb_rc_assignments (
   exp TEXT NOT NULL,did TEXT NOT NULL,variant TEXT NOT NULL,created INTEGER NOT NULL,
   PRIMARY KEY(exp,did));
   CREATE TABLE IF NOT EXISTS _nb_rc_events (
   seq INTEGER PRIMARY KEY AUTOINCREMENT,exp TEXT NOT NULL,did TEXT NOT NULL,
   variant TEXT NOT NULL,metric TEXT NOT NULL,created INTEGER NOT NULL);
   CREATE INDEX IF NOT EXISTS idx_nb_rc_events ON _nb_rc_events(exp,metric);`).Execute()
		return err
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		// client-facing
		e.Router.GET(Base+"/config/{name}", getConfig).Bind(apis.BodyLimit(0))
		e.Router.GET(Base+"/experiment/{name}/variant", getVariant)
		e.Router.POST(Base+"/experiment/{name}/event", trackEvent).Bind(apis.BodyLimit(1024))
		// superuser admin
		e.Router.GET(Base+"/configs", listConfigs).Bind(apis.RequireSuperuserAuth())
		e.Router.PUT(Base+"/config/{name}", putConfig).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(24<<10))
		e.Router.GET(Base+"/config/{name}/versions", configVersions).Bind(apis.RequireSuperuserAuth())
		e.Router.POST(Base+"/config/{name}/rollback", rollbackConfig).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		e.Router.GET(Base+"/experiments", listExperiments).Bind(apis.RequireSuperuserAuth())
		e.Router.PUT(Base+"/experiment/{name}", putExperiment).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(8<<10))
		e.Router.PATCH(Base+"/experiment/{name}", patchExperiment).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		e.Router.GET(Base+"/experiment/{name}/results", experimentResults).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})
}

// ---- remote config -------------------------------------------------------

type configRow struct {
	Name    string          `db:"name" json:"name"`
	Raw     string          `db:"value" json:"-"`
	Value   json.RawMessage `db:"-" json:"value"`
	Version int             `db:"version" json:"version"`
	Updated int64           `db:"updated" json:"updatedMs"`
}

func getConfig(e *core.RequestEvent) error {
	name := e.Request.PathValue("name")
	if !nameShape.MatchString(name) {
		return e.NotFoundError("Config not found.", nil)
	}
	var row configRow
	if err := e.App.DB().NewQuery("SELECT name,value,version,updated FROM _nb_rc_configs WHERE name={:n}").Bind(dbx.Params{"n": name}).One(&row); err != nil {
		return e.NotFoundError("Config not found.", nil)
	}
	e.Response.Header().Set("Cache-Control", "no-cache")
	return e.JSON(200, map[string]any{"name": row.Name, "value": json.RawMessage(row.Raw), "version": row.Version})
}

func putConfig(e *core.RequestEvent) error {
	name := e.Request.PathValue("name")
	if !nameShape.MatchString(name) {
		return e.BadRequestError("Config names are lowercase letters, digits, dots, underscores and hyphens.", nil)
	}
	var in struct {
		Value json.RawMessage `json:"value"`
	}
	if e.BindBody(&in) != nil || len(in.Value) == 0 || len(in.Value) > 16<<10 {
		return e.BadRequestError("Pass a JSON value up to 16 KB.", nil)
	}
	var probe any
	if json.Unmarshal(in.Value, &probe) != nil {
		return e.BadRequestError("Pass valid JSON.", nil)
	}
	now := time.Now().UnixMilli()
	err := e.App.RunInTransaction(func(tx core.App) error {
		p := dbx.Params{"n": name, "v": string(in.Value), "now": now}
		if _, err := tx.DB().NewQuery(`INSERT INTO _nb_rc_configs(name,value,version,updated) VALUES({:n},{:v},1,{:now})
   ON CONFLICT(name) DO UPDATE SET value={:v},version=version+1,updated={:now}`).Bind(p).Execute(); err != nil {
			return err
		}
		var version int
		if err := tx.DB().NewQuery("SELECT version FROM _nb_rc_configs WHERE name={:n}").Bind(p).Row(&version); err != nil {
			return err
		}
		p["ver"] = version
		_, err := tx.DB().NewQuery("INSERT INTO _nb_rc_versions(name,version,value,created) VALUES({:n},{:ver},{:v},{:now})").Bind(p).Execute()
		return err
	})
	if err != nil {
		return e.InternalServerError("Could not save the config.", nil)
	}
	notifyVersion(e.App, name)
	return getConfig(e)
}

func listConfigs(e *core.RequestEvent) error {
	rows := []configRow{}
	if err := e.App.DB().NewQuery("SELECT name,value,version,updated FROM _nb_rc_configs ORDER BY name").All(&rows); err != nil {
		return e.InternalServerError("Could not list configs.", nil)
	}
	for i := range rows {
		rows[i].Value = json.RawMessage(rows[i].Raw)
	}
	return e.JSON(200, map[string]any{"items": rows})
}

func configVersions(e *core.RequestEvent) error {
	name := e.Request.PathValue("name")
	rows := []struct {
		Version int    `db:"version"`
		Value   string `db:"value"`
		Created int64  `db:"created"`
	}{}
	if err := e.App.DB().NewQuery("SELECT version,value,created FROM _nb_rc_versions WHERE name={:n} ORDER BY version DESC LIMIT 50").Bind(dbx.Params{"n": name}).All(&rows); err != nil {
		return e.InternalServerError("Could not list versions.", nil)
	}
	items := []map[string]any{}
	for _, r := range rows {
		items = append(items, map[string]any{"version": r.Version, "value": json.RawMessage(r.Value), "createdMs": r.Created})
	}
	return e.JSON(200, map[string]any{"items": items})
}

func rollbackConfig(e *core.RequestEvent) error {
	name := e.Request.PathValue("name")
	var in struct {
		Version int `json:"version"`
	}
	if e.BindBody(&in) != nil || in.Version < 1 {
		return e.BadRequestError("Pass a version number.", nil)
	}
	var value string
	if err := e.App.DB().NewQuery("SELECT value FROM _nb_rc_versions WHERE name={:n} AND version={:v}").Bind(dbx.Params{"n": name, "v": in.Version}).Row(&value); err != nil {
		return e.NotFoundError("Version not found.", nil)
	}
	now := time.Now().UnixMilli()
	err := e.App.RunInTransaction(func(tx core.App) error {
		p := dbx.Params{"n": name, "v": value, "now": now}
		if _, err := tx.DB().NewQuery("UPDATE _nb_rc_configs SET value={:v},version=version+1,updated={:now} WHERE name={:n}").Bind(p).Execute(); err != nil {
			return err
		}
		var version int
		if err := tx.DB().NewQuery("SELECT version FROM _nb_rc_configs WHERE name={:n}").Bind(p).Row(&version); err != nil {
			return err
		}
		p["ver"] = version
		_, err := tx.DB().NewQuery("INSERT INTO _nb_rc_versions(name,version,value,created) VALUES({:n},{:ver},{:v},{:now})").Bind(p).Execute()
		return err
	})
	if err != nil {
		return e.InternalServerError("Could not roll back.", nil)
	}
	notifyVersion(e.App, name)
	return e.JSON(200, map[string]any{"rolledBackTo": in.Version})
}

// Send only an invalidation, not the value. The normal public config read
// remains the source of truth for initial load, reconnect and rollback.
func notifyVersion(app core.App, name string) {
	topic := configTopic + name
	for _, c := range app.SubscriptionsBroker().Clients() {
		for sub := range c.Subscriptions(topic + "?") {
			subscriptions.TrySend(c, subscriptions.Message{Name: sub, Data: []byte(`{"changed":true}`)})
		}
	}
}

// ---- experiments ---------------------------------------------------------

func parseVariants(raw json.RawMessage) ([]Variant, error) {
	var vs []Variant
	if json.Unmarshal(raw, &vs) != nil || len(vs) < 2 || len(vs) > 4 {
		return nil, errInput
	}
	total := 0
	seen := map[string]bool{}
	for _, v := range vs {
		if !nameShape.MatchString(v.Key) || seen[v.Key] || v.Weight <= 0 {
			return nil, errInput
		}
		seen[v.Key] = true
		total += v.Weight
	}
	if total != 100 {
		return nil, errInput
	}
	return vs, nil
}

// bucket maps a visitor onto 0-99 deterministically per experiment.
func bucket(exp, did string) int {
	sum := sha256.Sum256([]byte(exp + ":" + did))
	return int(binary.BigEndian.Uint32(sum[:4]) % 100)
}

func pickVariant(vs []Variant, b int) Variant {
	acc := 0
	for _, v := range vs {
		acc += v.Weight
		if b < acc {
			return v
		}
	}
	return vs[len(vs)-1]
}

func loadExperiment(app core.App, name string) (*Experiment, []Variant, error) {
	var row struct {
		Name     string `db:"name"`
		Variants string `db:"variants"`
		Status   string `db:"status"`
		Created  int64  `db:"created"`
	}
	if err := app.DB().NewQuery("SELECT name,variants,status,created FROM _nb_rc_experiments WHERE name={:n}").Bind(dbx.Params{"n": name}).One(&row); err != nil {
		return nil, nil, errInput
	}
	vs, err := parseVariants(json.RawMessage(row.Variants))
	if err != nil {
		return nil, nil, errInput
	}
	return &Experiment{Name: row.Name, Variants: json.RawMessage(row.Variants), Status: row.Status, Created: row.Created}, vs, nil
}

func putExperiment(e *core.RequestEvent) error {
	name := e.Request.PathValue("name")
	if !nameShape.MatchString(name) {
		return e.BadRequestError("Experiment names are lowercase letters, digits, dots, underscores and hyphens.", nil)
	}
	var in struct {
		Variants json.RawMessage `json:"variants"`
	}
	if e.BindBody(&in) != nil {
		return e.BadRequestError("Pass 2-4 variants.", nil)
	}
	vs, err := parseVariants(in.Variants)
	if err != nil {
		return e.BadRequestError("Pass 2-4 variants with unique keys, positive weights summing to 100.", nil)
	}
	raw, _ := json.Marshal(vs)
	p := dbx.Params{"n": name, "v": string(raw), "now": time.Now().UnixMilli()}
	_, err = e.App.DB().NewQuery(`INSERT INTO _nb_rc_experiments(name,variants,status,created) VALUES({:n},{:v},'draft',{:now})
  ON CONFLICT(name) DO UPDATE SET variants={:v}`).Bind(p).Execute()
	if err != nil {
		return e.InternalServerError("Could not save the experiment.", nil)
	}
	return e.JSON(200, map[string]any{"name": name, "variants": json.RawMessage(raw)})
}

func patchExperiment(e *core.RequestEvent) error {
	name := e.Request.PathValue("name")
	exp, _, err := loadExperiment(e.App, name)
	if err != nil {
		return e.NotFoundError("Experiment not found.", nil)
	}
	var in struct {
		Status string `json:"status"`
	}
	if e.BindBody(&in) != nil {
		return e.BadRequestError("Pass a status.", nil)
	}
	switch in.Status {
	case "running", "paused", "done":
	default:
		return e.BadRequestError("Status must be running, paused or done.", nil)
	}
	if _, err := e.App.DB().NewQuery("UPDATE _nb_rc_experiments SET status={:s} WHERE name={:n}").Bind(dbx.Params{"s": in.Status, "n": exp.Name}).Execute(); err != nil {
		return e.InternalServerError("Could not update the experiment.", nil)
	}
	return e.JSON(200, map[string]any{"name": exp.Name, "status": in.Status})
}

func listExperiments(e *core.RequestEvent) error {
	rows := []struct {
		Name     string `db:"name"`
		Variants string `db:"variants"`
		Status   string `db:"status"`
		Created  int64  `db:"created"`
	}{}
	if err := e.App.DB().NewQuery("SELECT name,variants,status,created FROM _nb_rc_experiments ORDER BY created DESC").All(&rows); err != nil {
		return e.InternalServerError("Could not list experiments.", nil)
	}
	items := []map[string]any{}
	for _, r := range rows {
		items = append(items, map[string]any{"name": r.Name, "variants": json.RawMessage(r.Variants), "status": r.Status, "createdMs": r.Created})
	}
	return e.JSON(200, map[string]any{"items": items})
}

// getVariant assigns the visitor a sticky variant and logs the assignment
// once. Only running experiments assign.
func getVariant(e *core.RequestEvent) error {
	name := e.Request.PathValue("name")
	did := e.Request.URL.Query().Get("distinctId")
	if !didShape.MatchString(did) {
		return e.BadRequestError("Pass a distinctId of 8-80 characters.", nil)
	}
	exp, vs, err := loadExperiment(e.App, name)
	if err != nil {
		return e.NotFoundError("Experiment not found.", nil)
	}
	if exp.Status != "running" {
		return e.BadRequestError("The experiment is not running.", nil)
	}
	// a logged assignment wins over recomputation, so mid-flight weight edits
	// never move a visitor between variants
	var variant string
	err = e.App.DB().NewQuery("SELECT variant FROM _nb_rc_assignments WHERE exp={:e} AND did={:d}").Bind(dbx.Params{"e": exp.Name, "d": did}).Row(&variant)
	if err != nil {
		variant = pickVariant(vs, bucket(exp.Name, did)).Key
		p := dbx.Params{"e": exp.Name, "d": did, "v": variant, "now": time.Now().UnixMilli()}
		_, _ = e.App.DB().NewQuery("INSERT OR IGNORE INTO _nb_rc_assignments(exp,did,variant,created) VALUES({:e},{:d},{:v},{:now})").Bind(p).Execute()
	}
	for _, v := range vs {
		if v.Key == variant {
			payload := v.Payload
			if len(payload) == 0 {
				payload = json.RawMessage(`{}`)
			}
			e.Response.Header().Set("Cache-Control", "no-store")
			return e.JSON(200, map[string]any{"experiment": exp.Name, "variant": v.Key, "payload": payload})
		}
	}
	return e.JSON(200, map[string]any{"experiment": exp.Name, "variant": variant, "payload": json.RawMessage(`{}`)})
}

func trackEvent(e *core.RequestEvent) error {
	name := e.Request.PathValue("name")
	exp, _, err := loadExperiment(e.App, name)
	if err != nil {
		return e.NotFoundError("Experiment not found.", nil)
	}
	var in struct {
		DID    string `json:"distinctId"`
		Metric string `json:"metric"`
	}
	if e.BindBody(&in) != nil || !didShape.MatchString(in.DID) || !nameShape.MatchString(in.Metric) {
		return e.BadRequestError("Pass a distinctId and a metric name.", nil)
	}
	// the event counts under the visitor's assigned variant
	var variant string
	if err := e.App.DB().NewQuery("SELECT variant FROM _nb_rc_assignments WHERE exp={:e} AND did={:d}").Bind(dbx.Params{"e": exp.Name, "d": in.DID}).Row(&variant); err != nil {
		return e.BadRequestError("Fetch a variant first so the metric can be attributed.", nil)
	}
	p := dbx.Params{"e": exp.Name, "d": in.DID, "v": variant, "m": in.Metric, "now": time.Now().UnixMilli()}
	if _, err := e.App.DB().NewQuery("INSERT INTO _nb_rc_events(exp,did,variant,metric,created) VALUES({:e},{:d},{:v},{:m},{:now})").Bind(p).Execute(); err != nil {
		return e.InternalServerError("Could not track the metric.", nil)
	}
	return e.JSON(http.StatusCreated, map[string]any{"tracked": true, "variant": variant})
}

func experimentResults(e *core.RequestEvent) error {
	name := e.Request.PathValue("name")
	exp, vs, err := loadExperiment(e.App, name)
	if err != nil {
		return e.NotFoundError("Experiment not found.", nil)
	}
	type variantResult struct {
		Variant   string         `json:"variant"`
		Assigned  int            `json:"assigned"`
		Metrics   map[string]int `json:"metrics"`
		Converted map[string]int `json:"distinctVisitors"`
	}
	out := []variantResult{}
	for _, v := range vs {
		vr := variantResult{Variant: v.Key, Metrics: map[string]int{}, Converted: map[string]int{}}
		p := dbx.Params{"e": exp.Name, "v": v.Key}
		_ = e.App.DB().NewQuery("SELECT count(*) FROM _nb_rc_assignments WHERE exp={:e} AND variant={:v}").Bind(p).Row(&vr.Assigned)
		metricRows := []struct {
			Metric string `db:"metric"`
			N      int    `db:"n"`
			D      int    `db:"d"`
		}{}
		_ = e.App.DB().NewQuery("SELECT metric, count(*) AS n, count(DISTINCT did) AS d FROM _nb_rc_events WHERE exp={:e} AND variant={:v} GROUP BY metric").Bind(p).All(&metricRows)
		for _, m := range metricRows {
			vr.Metrics[m.Metric] = m.N
			vr.Converted[m.Metric] = m.D
		}
		out = append(out, vr)
	}
	return e.JSON(200, map[string]any{"experiment": exp.Name, "status": exp.Status, "variants": out})
}
