package novaworkers

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/queues"
)

var stale = errors.New("stale revision")
var invalidDeployment = errors.New("invalid deployment")
var quota = errors.New("worker storage quota reached")

func decode(e *core.RequestEvent, value any) error {
	d := json.NewDecoder(e.Request.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		return e.BadRequestError("Invalid JSON request.", err)
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return e.BadRequestError("Send one JSON object.", nil)
	}
	return nil
}

func listWorkers(e *core.RequestEvent, enabled bool) error {
	uncached(e)
	rows := []workerRow{}
	if err := e.App.DB().NewQuery(`SELECT * FROM _nb_worker_apps ORDER BY name`).All(&rows); err != nil {
		return lookupError(e, err)
	}
	for i := range rows {
		if err := json.Unmarshal([]byte(rows[i].ConfRaw), &rows[i].Config); err != nil {
			return lookupError(e, err)
		}
	}
	return e.JSON(http.StatusOK, map[string]any{"workers": rows, "executionEnabled": enabled})
}

func (p *plugin) getWorker(e *core.RequestEvent) error {
	uncached(e)
	name := e.Request.PathValue("worker")
	releases := []releaseRow{}
	deployments := []deploymentRow{}
	var worker workerRow
	err := e.App.RunInTransaction(func(tx core.App) error {
		var err error
		worker, err = lookup(e.Request.Context(), tx, name)
		if err != nil {
			return err
		}
		p := dbx.Params{"worker": name}
		if err = tx.DB().NewQuery(`SELECT version,sha256,label,created FROM _nb_worker_releases WHERE worker={:worker} ORDER BY version DESC`).Bind(p).All(&releases); err != nil {
			return err
		}
		return tx.DB().NewQuery(`SELECT revision,primary_version,canary_version,canary_percent,actor,action,created FROM _nb_worker_deployments WHERE worker={:worker} ORDER BY revision DESC LIMIT 100`).Bind(p).All(&deployments)
	})
	if err != nil {
		return lookupError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"worker": worker, "releases": releases, "deployments": deployments, "metrics": p.meters.forWorker(name, releases)})
}

func validateConfig(app core.App, conf *Config) error {
	switch conf.Access {
	case "disabled", "public":
		if conf.AuthCollection != "" {
			return errors.New("Select authenticated access to use an auth collection.")
		}
	case "authenticated":
		if !idRE.MatchString(conf.AuthCollection) {
			return errors.New("Select an eligible auth collection ID.")
		}
		c, err := app.FindCollectionByNameOrId(conf.AuthCollection)
		if err != nil || c.Id != conf.AuthCollection || !c.IsAuth() || c.Name == core.CollectionNameSuperusers {
			return errors.New("Select an eligible auth collection ID (not superusers).")
		}
	default:
		return errors.New("Access must be disabled, public, or authenticated.")
	}
	switch conf.Rooms {
	case "", "disabled":
		conf.Rooms = "disabled"
	case "private", "shared":
		if conf.Access != "authenticated" {
			return errors.New("Rooms require authenticated access.")
		}
	default:
		return errors.New("Rooms must be disabled, private, or shared.")
	}
	if len(conf.Routes) > 32 || len(conf.Bindings) > 12 {
		return errors.New("Use up to 32 routes and 12 bindings.")
	}
	if conf.Routes == nil {
		conf.Routes = []Route{}
	}
	if conf.Bindings == nil {
		conf.Bindings = []Binding{}
	}
	seen := map[Route]bool{}
	for i := range conf.Routes {
		r := &conf.Routes[i]
		r.Method = strings.ToUpper(r.Method)
		if !validPath(r.Path, true) || r.Method != "*" && !slices.Contains(methods, r.Method) || seen[*r] {
			return errors.New("Each route needs a unique method and a path like /, /cart, or /orders/*.")
		}
		seen[*r] = true
	}
	names := map[string]bool{}
	for _, b := range conf.Bindings {
		if !aliasRE.MatchString(b.Name) || names[b.Name] || slices.Contains([]string{"constructor", "prototype", "__proto__"}, b.Name) {
			return errors.New("Binding names must be unique identifiers.")
		}
		names[b.Name] = true
		switch b.Kind {
		case "sqlite", "storage":
			if b.QueueID != "" {
				return errors.New("Only a queue binding can specify a queue ID.")
			}
		case "queue":
			_, err := approvedQueue(app, b.QueueID)
			if err != nil {
				return errors.New("Queue bindings require an existing pull queue record ID.")
			}
		default:
			return errors.New("Binding kinds are sqlite, storage, and queue.")
		}
	}
	return nil
}

func approvedQueue(app core.App, id string) (*core.Record, error) {
	if !idRE.MatchString(id) {
		return nil, errors.New("invalid queue ID")
	}
	q, err := app.FindRecordById(queues.QueuesCollection, id)
	if err != nil {
		return nil, err
	}
	if q.GetString("handler_type") != "pull" {
		return nil, errors.New("queue is not a pull queue")
	}
	return q, nil
}

func configureWorker(e *core.RequestEvent) error {
	uncached(e)
	name := e.Request.PathValue("worker")
	if !nameRE.MatchString(name) {
		return e.BadRequestError("Use a worker name of up to 48 lowercase letters, digits or hyphens starting with a letter.", nil)
	}
	var req struct {
		Revision *int   `json:"revision"`
		Config   Config `json:"config"`
	}
	if err := decode(e, &req); err != nil {
		return err
	}
	if req.Revision == nil || *req.Revision < 0 {
		return e.BadRequestError("Pass the current revision (0 for a new worker).", nil)
	}
	if err := validateConfig(e.App, &req.Config); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	configJSON, err := json.Marshal(req.Config)
	if err != nil {
		return lookupError(e, err)
	}
	created := *req.Revision == 0
	p := dbx.Params{"name": name, "config": string(configJSON), "revision": *req.Revision, "now": time.Now().UnixMilli()}
	err = e.App.RunInTransaction(func(tx core.App) error {
		var result sql.Result
		var err error
		if created {
			var count int
			if err := tx.DB().NewQuery(`SELECT COUNT(*) FROM _nb_worker_apps`).Row(&count); err != nil {
				return err
			}
			if count >= 128 {
				return quota
			}
			result, err = tx.DB().NewQuery(`INSERT INTO _nb_worker_apps (name,config,revision,updated) VALUES({:name},{:config},1,{:now}) ON CONFLICT(name) DO NOTHING`).Bind(p).Execute()
		} else {
			result, err = tx.DB().NewQuery(`UPDATE _nb_worker_apps SET config={:config},revision=revision+1,updated={:now} WHERE name={:name} AND revision={:revision}`).Bind(p).Execute()
		}
		return changed(result, err)
	})
	if errors.Is(err, stale) {
		return conflict(e, "Worker revision changed. Reload before saving.")
	}
	if errors.Is(err, quota) {
		return conflict(e, "This server already has 128 workers.")
	}
	if err != nil {
		return lookupError(e, err)
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	return e.JSON(status, map[string]any{"name": name, "revision": *req.Revision + 1})
}

func changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return stale
	}
	return nil
}

func publishRelease(e *core.RequestEvent) error {
	uncached(e)
	name := e.Request.PathValue("worker")
	var req struct {
		Source string `json:"source"`
		Label  string `json:"label"`
	}
	if err := decode(e, &req); err != nil {
		return err
	}
	if len(req.Source) > maxCode || strings.TrimSpace(req.Source) == "" || !utf8.ValidString(req.Source) || len(req.Label) > 100 {
		return e.BadRequestError("Provide JavaScript (up to 128 KiB) and an optional label of up to 100 bytes.", nil)
	}
	if _, err := compileSource(req.Source); err != nil {
		return e.BadRequestError("JavaScript did not compile: "+err.Error(), nil)
	}
	sum := sha256.Sum256([]byte(req.Source))
	row := releaseRow{SHA256: hex.EncodeToString(sum[:]), Label: req.Label, Created: time.Now().UnixMilli()}
	err := e.App.RunInTransaction(func(tx core.App) error {
		if _, err := lookup(e.Request.Context(), tx, name); err != nil {
			return err
		}
		if err := tx.DB().NewQuery(`SELECT COALESCE(MAX(version),0)+1 FROM _nb_worker_releases WHERE worker={:worker}`).Bind(dbx.Params{"worker": name}).Row(&row.Version); err != nil {
			return err
		}
		if row.Version > 256 {
			return quota
		}
		_, err := tx.DB().NewQuery(`INSERT INTO _nb_worker_releases(worker,version,sha256,label,source,created) VALUES({:worker},{:version},{:hash},{:label},{:source},{:at})`).
			Bind(dbx.Params{"worker": name, "version": row.Version, "hash": row.SHA256, "label": row.Label, "source": req.Source, "at": row.Created}).Execute()
		return err
	})
	if errors.Is(err, quota) {
		return conflict(e, "This worker already has 256 releases.")
	}
	if err != nil {
		return lookupError(e, err)
	}
	return e.JSON(http.StatusCreated, row)
}

func getRelease(e *core.RequestEvent) error {
	uncached(e)
	v, err := strconv.Atoi(e.Request.PathValue("version"))
	if err != nil || v < 1 {
		return e.NotFoundError("Version not found.", nil)
	}
	row, err := lookupRelease(e.Request.Context(), e.App, e.Request.PathValue("worker"), v)
	if err != nil {
		return lookupError(e, err)
	}
	return e.JSON(http.StatusOK, row)
}

func deployRelease(e *core.RequestEvent) error {
	var req struct {
		Revision int `json:"revision"`
		Primary  int `json:"primary"`
		Canary   int `json:"canary"`
		Percent  int `json:"percent"`
	}
	if err := decode(e, &req); err != nil {
		return err
	}
	if req.Revision < 1 || req.Primary < 1 || req.Percent < 0 || req.Percent > 99 || req.Canary < 0 || req.Canary == req.Primary || (req.Canary == 0) != (req.Percent == 0) {
		return e.BadRequestError("Set the current revision and a stable release. A distinct canary release takes 1 to 99 percent; promote it by making it stable.", nil)
	}
	return updateDeployment(e, req.Revision, req.Primary, req.Canary, req.Percent, 0)
}

func rollbackRelease(e *core.RequestEvent) error {
	var req struct {
		Revision   int `json:"revision"`
		Deployment int `json:"deploymentRevision"`
	}
	if err := decode(e, &req); err != nil {
		return err
	}
	if req.Revision < 1 || req.Deployment < 1 || req.Deployment > req.Revision {
		return e.BadRequestError("Provide the current revision and a known deployment revision.", nil)
	}
	return updateDeployment(e, req.Revision, 0, 0, 0, req.Deployment)
}

func updateDeployment(e *core.RequestEvent, rev, primary, canary, percent, rollback int) error {
	uncached(e)
	name := e.Request.PathValue("worker")
	p := dbx.Params{"name": name, "revision": rev, "now": time.Now().UnixMilli(), "actor": e.Auth.Id, "action": "deploy"}
	err := e.App.RunInTransaction(func(tx core.App) error {
		row, err := lookup(e.Request.Context(), tx, name)
		if err != nil {
			return err
		}
		if row.Revision != rev {
			return stale
		}
		if rollback != 0 {
			if err := tx.DB().NewQuery(`SELECT primary_version FROM _nb_worker_deployments WHERE worker={:name} AND revision={:rollback}`).Bind(dbx.Params{"name": name, "rollback": rollback}).Row(&primary); err != nil {
				return err
			}
			p["action"] = fmt.Sprintf("rollback:%d", rollback)
		}
		for _, v := range []int{primary, canary} {
			if v == 0 {
				continue
			}
			var n int
			if err := tx.DB().NewQuery(`SELECT COUNT(*) FROM _nb_worker_releases WHERE worker={:name} AND version={:v}`).Bind(dbx.Params{"name": name, "v": v}).Row(&n); err != nil {
				return err
			}
			if n != 1 {
				return invalidDeployment
			}
		}
		p["primary"], p["canary"], p["percent"] = primary, canary, percent
		res, err := tx.DB().NewQuery(`UPDATE _nb_worker_apps SET primary_version={:primary},canary_version={:canary},canary_percent={:percent},revision=revision+1,updated={:now} WHERE name={:name} AND revision={:revision}`).Bind(p).Execute()
		if err := changed(res, err); err != nil {
			return err
		}
		_, err = tx.DB().NewQuery(`INSERT INTO _nb_worker_deployments(worker,revision,primary_version,canary_version,canary_percent,actor,action,created) VALUES({:name},{:revision}+1,{:primary},{:canary},{:percent},{:actor},{:action},{:now})`).Bind(p).Execute()
		return err
	})
	if errors.Is(err, stale) {
		return conflict(e, "Worker revision changed. Reload before deploying.")
	}
	if errors.Is(err, invalidDeployment) {
		return e.BadRequestError("Each release must exist on this worker.", nil)
	}
	if err != nil {
		return lookupError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"revision": rev + 1, "primary": primary, "canary": canary, "percent": percent})
}
