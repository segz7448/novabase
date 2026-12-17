package novaworkers

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

const (
	maxWorkerRooms   = 256
	maxSharedRooms   = 64
	maxPrivateRooms  = 32 // per account
	maxRoomState     = 24 << 10
	maxRoomResult    = 16 << 10
	rememberCommands = 16
)

type roomRow struct {
	Scope    string `db:"scope" json:"scope"`
	Room     string `db:"room" json:"room"`
	Revision int    `db:"revision" json:"revision"`
	Updated  int64  `db:"updated" json:"updatedAt"`
}

type commandRequest struct {
	ID               string          `json:"id"`
	ExpectedRevision *int            `json:"expectedRevision,omitempty"`
	Command          json.RawMessage `json:"command"`
}

type commandResponse struct {
	Revision int             `json:"revision"`
	Version  int             `json:"version"`
	Result   json.RawMessage `json:"result"`
}

func listRooms(e *core.RequestEvent) error {
	uncached(e)
	name := e.Request.PathValue("worker")
	if _, err := lookup(e.Request.Context(), e.App, name); err != nil {
		return lookupError(e, err)
	}
	items := []roomRow{}
	if err := e.App.DB().NewQuery(`SELECT scope,room,revision,updated FROM _nb_worker_rooms WHERE worker={:worker} ORDER BY updated DESC,scope,room LIMIT 256`).Bind(dbx.Params{"worker": name}).All(&items); err != nil {
		return lookupError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"rooms": items})
}

func (p *plugin) serveRoom(e *core.RequestEvent) error {
	uncached(e)
	ctx := e.Request.Context()
	name, room := e.Request.PathValue("worker"), e.Request.PathValue("room")
	if !nameRE.MatchString(name) || !commandIDRE.MatchString(room) {
		return e.NotFoundError("Room route not found.", nil)
	}
	worker, err := lookup(ctx, e.App, name)
	if err != nil {
		return lookupError(e, err)
	}
	eligible := func(w workerRow) bool {
		return w.Primary > 0 && w.Config.Access == "authenticated" && w.Config.Rooms != "disabled" && w.Config.allow(e)
	}
	if !eligible(worker) {
		return e.NotFoundError("Room route not found.", nil)
	}
	var req commandRequest
	if err := decode(e, &req); err != nil {
		return err
	}
	if !commandIDRE.MatchString(req.ID) || len(req.Command) == 0 || req.ExpectedRevision != nil && *req.ExpectedRevision < 0 {
		return e.BadRequestError("Send an id, a JSON command, and optionally a nonnegative expectedRevision.", nil)
	}
	fingerprinted, err := json.Marshal(req)
	if err != nil {
		return e.BadRequestError("Invalid room command.", nil)
	}
	sum := sha256.Sum256(fingerprinted)
	fingerprint := hex.EncodeToString(sum[:])
	finish, err := p.slot(e)
	if err != nil {
		return err
	}
	defer finish()
	var encoded []byte
	var version int
	replay, invoked := false, false
	err = e.App.RunInTransaction(func(tx core.App) error {
		worker, err := lookup(ctx, tx, name)
		if err != nil {
			return err
		}
		if !eligible(worker) {
			return e.NotFoundError("Room route not found.", nil)
		}
		actor := e.Auth.Collection().Id + ":" + e.Auth.Id
		scope, limit := "shared:"+e.Auth.Collection().Id, maxSharedRooms
		if worker.Config.Rooms == "private" {
			scope, limit = "private:"+actor, maxPrivateRooms
		}
		args := dbx.Params{"worker": name, "scope": scope, "room": room, "actor": actor, "id": req.ID}
		query := func(sql string) *dbx.Query { return tx.DB().NewQuery(sql).WithContext(ctx).Bind(args) }
		var repeat struct {
			Fingerprint string `db:"fingerprint"`
			Response    string `db:"response"`
		}
		err = query(`SELECT fingerprint,response FROM _nb_worker_commands WHERE worker={:worker} AND scope={:scope} AND room={:room} AND actor={:actor} AND request_id={:id}`).One(&repeat)
		if err == nil {
			if repeat.Fingerprint != fingerprint {
				return conflict(e, "This command ID was already used for a different request.")
			}
			encoded, replay = []byte(repeat.Response), true
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var state struct {
			JSON     string `db:"state"`
			Revision int    `db:"revision"`
		}
		err = query(`SELECT state,revision FROM _nb_worker_rooms WHERE worker={:worker} AND scope={:scope} AND room={:room}`).One(&state)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			state.JSON = "null"
			var number int
			if err := query(`SELECT COUNT(*) FROM _nb_worker_rooms WHERE worker={:worker}`).Row(&number); err != nil {
				return err
			}
			if number >= maxWorkerRooms {
				return quota
			}
			if err := query(`SELECT COUNT(*) FROM _nb_worker_rooms WHERE worker={:worker} AND scope={:scope}`).Row(&number); err != nil {
				return err
			}
			if number >= limit {
				return quota
			}
		}
		if req.ExpectedRevision != nil && *req.ExpectedRevision != state.Revision {
			return conflict(e, "Room revision changed. Reload the room and retry.")
		}
		// Canary by room rather than user keeps simultaneous commands on one
		// release. A staged release still must be state-schema compatible.
		version = worker.chooseRelease("room:" + scope + ":" + room)
		release, err := lookupRelease(ctx, tx, name, version)
		if err != nil {
			return err
		}
		payload := map[string]any{"room": room, "revision": state.Revision, "command": req.Command, "auth": authIdentity(e)}
		invoked = true
		output, err := execute(ctx, tx, worker, release, "room", payload, state.JSON, true)
		if err != nil {
			return err
		}
		var next struct {
			State  json.RawMessage `json:"state"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(output, &next); err != nil || len(next.State) == 0 || len(next.State) > maxRoomState || len(next.Result) == 0 || len(next.Result) > maxRoomResult {
			return badOutput
		}
		revision := state.Revision + 1
		encoded, err = json.Marshal(commandResponse{Revision: revision, Version: version, Result: next.Result})
		if err != nil {
			return err
		}
		args["next"], args["revision"], args["updated"] = string(next.State), revision, time.Now().UnixMilli()
		_, err = query(`INSERT INTO _nb_worker_rooms(worker,scope,room,state,revision,updated) VALUES({:worker},{:scope},{:room},{:next},{:revision},{:updated}) ON CONFLICT(worker,scope,room) DO UPDATE SET state=excluded.state,revision=excluded.revision,updated=excluded.updated`).Execute()
		if err != nil {
			return err
		}
		args["response"], args["fingerprint"], args["cutoff"] = string(encoded), fingerprint, revision-rememberCommands
		_, err = query(`INSERT INTO _nb_worker_commands(worker,scope,room,actor,request_id,fingerprint,response,revision) VALUES({:worker},{:scope},{:room},{:actor},{:id},{:fingerprint},{:response},{:revision})`).Execute()
		if err != nil {
			return err
		}
		_, err = query(`DELETE FROM _nb_worker_commands WHERE worker={:worker} AND scope={:scope} AND room={:room} AND revision<= {:cutoff}`).Execute()
		return err
	})
	if invoked {
		p.meters.record(name, version, err, 200)
	}
	if err != nil {
		return executionError(e, name, version, err)
	}
	if replay {
		e.Response.Header().Set("X-Nova-Room-Replayed", "true")
	} else {
		e.Response.Header().Set("X-Nova-Worker-Version", strconv.Itoa(version))
	}
	return e.Blob(http.StatusOK, "application/json; charset=utf-8", encoded)
}

// inspectRoom and removeRoom are superuser-only. Room state is never returned
// by a generic application endpoint, where access rules are defined by the JS.
func inspectRoom(e *core.RequestEvent) error {
	uncached(e)
	p, err := roomAdminArgs(e)
	if err != nil {
		return err
	}
	var row struct {
		roomRow
		State string `db:"state" json:"-"`
	}
	if err := e.App.DB().NewQuery(`SELECT scope,room,revision,updated,state FROM _nb_worker_rooms WHERE worker={:worker} AND scope={:scope} AND room={:room}`).Bind(p).One(&row); err != nil {
		return lookupError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"room": row.roomRow, "state": json.RawMessage(row.State)})
}

func removeRoom(e *core.RequestEvent) error {
	uncached(e)
	p, err := roomAdminArgs(e)
	if err != nil {
		return err
	}
	rev, err := strconv.Atoi(e.Request.URL.Query().Get("revision"))
	if err != nil || rev < 1 {
		return e.BadRequestError("Provide the current room revision.", nil)
	}
	p["revision"] = rev
	res, err := e.App.DB().NewQuery(`DELETE FROM _nb_worker_rooms WHERE worker={:worker} AND scope={:scope} AND room={:room} AND revision={:revision}`).Bind(p).Execute()
	err = changed(res, err)
	if errors.Is(err, stale) {
		return conflict(e, "Room revision changed or the room no longer exists.")
	}
	if err != nil {
		return lookupError(e, err)
	}
	return e.NoContent(204)
}

func roomAdminArgs(e *core.RequestEvent) (dbx.Params, error) {
	name, room, scope := e.Request.PathValue("worker"), e.Request.PathValue("room"), e.Request.URL.Query().Get("scope")
	if !nameRE.MatchString(name) || !commandIDRE.MatchString(room) || len(scope) < 7 || len(scope) > 160 {
		return nil, e.BadRequestError("Provide a valid room and scope.", nil)
	}
	return dbx.Params{"worker": name, "scope": scope, "room": room}, nil
}
