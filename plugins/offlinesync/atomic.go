package offlinesync

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

var atomicID = regexp.MustCompile(`^[A-Za-z0-9_-]{20,64}$`)
var revisionMismatch = errors.New("offline change set revision mismatch")

type changeOperation struct {
	Collection string         `json:"collection"`
	ID         string         `json:"id"`
	Kind       string         `json:"kind"`
	Revision   string         `json:"revision,omitempty"`
	Values     map[string]any `json:"values,omitempty"`
	BaseValues map[string]any `json:"baseValues,omitempty"`
}

func changeSetHandler(plugins []*plugin) func(*core.RequestEvent) error {
	byCollection := make(map[string]*plugin, len(plugins))
	for _, p := range plugins {
		byCollection[p.collection] = p
	}
	return func(e *core.RequestEvent) error {
		e.Response.Header().Set("Cache-Control", "no-store")
		var input struct {
			ID         string            `json:"id"`
			Operations []changeOperation `json:"operations"`
		}
		if e.BindBody(&input) != nil || !atomicID.MatchString(input.ID) || len(input.Operations) == 0 || len(input.Operations) > 25 {
			return e.BadRequestError("Supply a stable change set ID and 1 to 25 operations.", nil)
		}
		seen := map[[2]string]bool{}
		for _, op := range input.Operations {
			key := [2]string{op.Collection, op.ID}
			if seen[key] || byCollection[op.Collection] == nil || op.ID == "" || len(op.ID) > 255 || len(op.Values) > 32 || (op.BaseValues != nil && (op.Kind != "update" || !validBase(op.BaseValues, op.Values))) {
				return e.BadRequestError("Invalid collection, record, or duplicate operation.", nil)
			}
			seen[key] = true
			switch op.Kind {
			case "create":
				if !clientID.MatchString(op.ID) || op.Revision != "" {
					return e.BadRequestError("Invalid create operation.", nil)
				}
			case "update":
				if len(op.Revision) != 32 || len(op.Values) == 0 {
					return e.BadRequestError("Updates require a revision and changed fields.", nil)
				}
			case "delete":
				if len(op.Revision) != 32 || len(op.Values) != 0 {
					return e.BadRequestError("Deletes require a revision and no fields.", nil)
				}
			default:
				return e.BadRequestError("Unknown change set operation.", nil)
			}
		}
		encoded, err := json.Marshal(input.Operations)
		if err != nil {
			return e.BadRequestError("Invalid offline field values.", nil)
		}
		digest := sha256.Sum256(encoded)
		params := dbx.Params{"actor": e.Auth.Collection().Id + ":" + e.Auth.Id, "id": input.ID, "digest": hex.EncodeToString(digest[:])}
		replay, reused, at := false, false, 0
		err = e.App.RunInTransaction(func(tx core.App) error {
			var prior string
			err := tx.DB().NewQuery(`SELECT digest FROM _nb_sync_change_set WHERE actor={:actor} AND request_id={:id}`).Bind(params).Row(&prior)
			if err == nil {
				replay = prior == params["digest"]
				reused = !replay
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			for i, op := range input.Operations {
				at = i
				if err := byCollection[op.Collection].applyAtomic(tx, e, op); err != nil {
					return err
				}
			}
			_, err = tx.DB().NewQuery(`INSERT INTO _nb_sync_change_set(actor,request_id,digest) VALUES ({:actor},{:id},{:digest})`).Bind(params).Execute()
			return err
		})
		if reused {
			return e.JSON(http.StatusConflict, map[string]any{"code": "id_reused"})
		}
		if errors.Is(err, revisionMismatch) {
			// No old or current values are embedded in the permanent receipt. The
			// caller can pull the conflicting record under its current access rules.
			return e.JSON(http.StatusConflict, map[string]any{"code": "revision_conflict", "operation": at})
		}
		if err != nil {
			return err
		}
		return e.JSON(http.StatusOK, map[string]any{"id": input.ID, "committed": true, "replayed": replay})
	}
}

func (p *plugin) applyAtomic(tx core.App, e *core.RequestEvent, op changeOperation) error {
	c, err := tx.FindCachedCollectionByNameOrId(p.collection)
	if err != nil || !p.eligible(c) {
		return e.NotFoundError("", nil)
	}
	fields := make(map[string]any, len(op.Values)+1)
	for f, value := range op.Values {
		if !p.writable(c, f) {
			return e.BadRequestError("A field is not writable through offline sync.", nil)
		}
		fields[f] = value
	}
	if op.Kind == "create" {
		fields["id"] = op.ID
		return apis.ApplyOfflineCreate(tx, e, c, fields)
	}
	r, err := tx.FindRecordById(c, op.ID)
	if err != nil {
		return e.NotFoundError("", nil)
	}
	info, err := e.RequestInfo()
	if err != nil {
		return err
	}
	view := *info
	view.Method, view.Query, view.Body = http.MethodGet, nil, nil
	if ok, _ := tx.CanAccessRecord(r, &view, c.ViewRule); !ok {
		return e.NotFoundError("", nil)
	}
	write, rule := view, c.UpdateRule
	write.Method, write.Body = http.MethodPatch, fields
	if op.Kind == "delete" {
		write.Method, write.Body, rule = http.MethodDelete, nil, c.DeleteRule
	}
	if ok, _ := tx.CanAccessRecord(r, &write, rule); !ok {
		return e.NotFoundError("", nil)
	}
	// No need to seed an unseen revision to compare with a client value.
	var revision string
	qerr := tx.DB().NewQuery(`SELECT revision FROM _nb_sync_revision WHERE collection_id={:col} AND record_id={:rec}`).Bind(keys(r)).Row(&revision)
	if qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
		return qerr
	}
	if revision != op.Revision {
		if op.Kind != "update" || op.BaseValues == nil {
			return revisionMismatch
		}
		current, err := p.pack(tx, e, r)
		if err != nil {
			return err
		}
		merge, alreadyApplied := compareBase(op.BaseValues, fields, current.Values)
		if !merge {
			return revisionMismatch
		}
		if alreadyApplied {
			return nil
		}
	}
	if op.Kind == "delete" {
		return apis.ApplyOfflineDelete(tx, e, c, op.ID)
	}
	return apis.ApplyOfflineUpdate(tx, e, c, op.ID, fields)
}
