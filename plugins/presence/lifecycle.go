package presence

import (
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
)

func ensureLifecycle(app core.App) error {
	_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_presence_consent (actor_col TEXT NOT NULL, actor_id TEXT NOT NULL, PRIMARY KEY(actor_col,actor_id));
 CREATE TABLE IF NOT EXISTS _nb_presence_seen (room TEXT NOT NULL, actor_col TEXT NOT NULL, actor_id TEXT NOT NULL, seen INTEGER NOT NULL, PRIMARY KEY(room,actor_col,actor_id));
 CREATE TABLE IF NOT EXISTS _nb_presence_checkpoint (room TEXT NOT NULL, actor_col TEXT NOT NULL, actor_id TEXT NOT NULL, seen INTEGER NOT NULL, PRIMARY KEY(room,actor_col,actor_id));
 CREATE TABLE IF NOT EXISTS _nb_presence_lease (room TEXT NOT NULL, kind TEXT NOT NULL, resource TEXT NOT NULL, client TEXT NOT NULL, actor_col TEXT NOT NULL, actor_id TEXT NOT NULL, expires INTEGER NOT NULL, PRIMARY KEY(room,kind,resource,client));
 CREATE INDEX IF NOT EXISTS _nb_presence_lease_exp ON _nb_presence_lease(expires);
 INSERT INTO _nb_presence_seen(room,actor_col,actor_id,seen) SELECT room,actor_col,actor_id,seen FROM _nb_presence_checkpoint
 WHERE EXISTS(SELECT 1 FROM _nb_presence_consent c WHERE c.actor_col=_nb_presence_checkpoint.actor_col AND c.actor_id=_nb_presence_checkpoint.actor_id)
 ON CONFLICT(room,actor_col,actor_id) DO UPDATE SET seen=max(seen,excluded.seen);
 DELETE FROM _nb_presence_checkpoint;
 DELETE FROM _nb_presence_lease;`).Execute()
	return err
}

func (p *plugin) bindLifecycle(e *core.ServeEvent) {
	group := e.Router.Group("/api/novabase/presence").Bind(apis.RequireAuth())
	group.PUT("/last-seen", p.consent).Bind(apis.BodyLimit(512))
	group.GET("/{room}/last-seen/{collection}/{record}", p.lastSeen)
	group.PUT("/{room}/leases", p.setLease).Bind(apis.BodyLimit(1024))
	group.GET("/{room}/leases/{kind}/{resource}", p.getLeases)
}

func (p *plugin) consent(e *core.RequestEvent) error {
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if e.BindBody(&in) != nil || in.Enabled == nil {
		return e.BadRequestError("Supply the last-seen opt-in setting.", nil)
	}
	params := dbx.Params{"col": e.Auth.Collection().Id, "id": e.Auth.Id}
	err := e.App.RunInTransaction(func(tx core.App) error {
		if *in.Enabled {
			_, err := tx.DB().NewQuery(`INSERT OR IGNORE INTO _nb_presence_consent VALUES ({:col},{:id})`).Bind(params).Execute()
			return err
		}
		if _, err := tx.DB().NewQuery(`DELETE FROM _nb_presence_consent WHERE actor_col={:col} AND actor_id={:id}`).Bind(params).Execute(); err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery(`DELETE FROM _nb_presence_seen WHERE actor_col={:col} AND actor_id={:id}`).Bind(params).Execute(); err != nil {
			return err
		}
		_, err := tx.DB().NewQuery(`DELETE FROM _nb_presence_checkpoint WHERE actor_col={:col} AND actor_id={:id}`).Bind(params).Execute()
		return err
	})
	if err != nil {
		return err
	}
	return e.NoContent(http.StatusNoContent)
}

func (p *plugin) checkpoint(room *core.Record, actor key, now time.Time) {
	_, err := p.app.DB().NewQuery(`INSERT INTO _nb_presence_checkpoint(room,actor_col,actor_id,seen)
 SELECT {:room},{:col},{:id},{:now} WHERE EXISTS(SELECT 1 FROM _nb_presence_consent WHERE actor_col={:col} AND actor_id={:id})
 ON CONFLICT(room,actor_col,actor_id) DO UPDATE SET seen=max(seen,excluded.seen)`).Bind(dbx.Params{"room": room.Id, "col": actor.col, "id": actor.id, "now": now.UnixMilli()}).Execute()
	if err != nil {
		p.app.Logger().Warn("Could not checkpoint presence", "error", err)
	} else if p.quietCleanup != nil {
		p.quietCleanup()
	}
}

func (p *plugin) noteLastSeen(room *core.Record, actor key) {
	args := dbx.Params{"room": room.Id, "col": actor.col, "id": actor.id, "now": time.Now().UnixMilli()}
	err := p.app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`DELETE FROM _nb_presence_checkpoint WHERE room={:room} AND actor_col={:col} AND actor_id={:id}`).Bind(args).Execute(); err != nil {
			return err
		}
		record, err := tx.FindRecordById(actor.col, actor.id)
		if err != nil || !roomAllowed(tx, room, record) {
			return nil
		}
		_, err = tx.DB().NewQuery(`INSERT INTO _nb_presence_seen(room,actor_col,actor_id,seen)
   SELECT {:room},{:col},{:id},{:now} WHERE EXISTS(SELECT 1 FROM _nb_presence_consent WHERE actor_col={:col} AND actor_id={:id})
   ON CONFLICT(room,actor_col,actor_id) DO UPDATE SET seen=max(seen,excluded.seen)`).Bind(args).Execute()
		return err
	})
	if err != nil {
		p.app.Logger().Warn("Could not record last-seen timestamp", "error", err)
	} else if p.quietCleanup != nil {
		p.quietCleanup()
	}
}

func (p *plugin) checkpointActive() {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for _, oldRoom := range p.previousRooms {
		room := findRoom(p.app, oldRoom.GetString("name"))
		if room == nil || room.Id != oldRoom.Id {
			continue
		}
		for actor := range p.snapshot(room, p.app.SubscriptionsBroker().Clients(), nil) {
			p.checkpoint(room, actor, now)
		}
	}
}

func (p *plugin) lastSeen(e *core.RequestEvent) error {
	room := findRoom(e.App, e.Request.PathValue("room"))
	if !roomAllowed(e.App, room, e.Auth) {
		return e.ForbiddenError("Room access denied.", nil)
	}
	r, err := e.App.FindRecordById(e.Request.PathValue("collection"), e.Request.PathValue("record"))
	if err != nil || !r.Collection().IsAuth() || !roomAllowed(e.App, room, r) {
		return e.NotFoundError("Last seen unavailable.", nil)
	}
	var seen int64
	err = e.App.DB().NewQuery(`SELECT seen FROM _nb_presence_seen WHERE room={:room} AND actor_col={:col} AND actor_id={:id}`).Bind(dbx.Params{"room": room.Id, "col": r.Collection().Id, "id": r.Id}).Row(&seen)
	e.Response.Header().Set("Cache-Control", "no-store")
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Last seen unavailable.", nil)
	}
	if err != nil {
		return err
	}
	snapshot := p.snapshot(room, e.App.SubscriptionsBroker().Clients(), nil)
	return e.JSON(http.StatusOK, map[string]any{"lastSeenMs": seen, "online": snapshot[key{r.Collection().Id, r.Id}] != nil})
}

type lease struct {
	Client     string `db:"client" json:"-"`
	Collection string `db:"actor_col" json:"collection"`
	ID         string `db:"actor_id" json:"id"`
	Expires    int64  `db:"expires" json:"expiresMs"`
}

func leaseValid(kind, resource string) bool {
	return (kind == "typing" || kind == "lock") && roomNamePattern.MatchString(resource)
}

func (p *plugin) setLease(e *core.RequestEvent) error {
	room := findRoom(e.App, e.Request.PathValue("room"))
	if !roomAllowed(e.App, room, e.Auth) {
		return e.ForbiddenError("Room access denied.", nil)
	}
	var in struct {
		Client   string `json:"clientId"`
		Kind     string `json:"kind"`
		Resource string `json:"resource"`
		Release  bool   `json:"release"`
	}
	if e.BindBody(&in) != nil || !leaseValid(in.Kind, in.Resource) {
		return e.BadRequestError("Supply a connection and a typing or lock resource.", nil)
	}
	client, clientErr := e.App.SubscriptionsBroker().ClientById(in.Client)
	if clientErr != nil || client.IsDiscarded() {
		return e.ForbiddenError("An active subscribed connection is required.", nil)
	}
	auth := clientAuth(client)
	if auth == nil || auth.Id != e.Auth.Id || auth.Collection().Id != e.Auth.Collection().Id || !subscribed(client, Topic+"/"+room.GetString("name")) {
		return e.ForbiddenError("An active subscribed connection is required.", nil)
	}
	now := time.Now().UTC()
	args := dbx.Params{"room": room.Id, "kind": in.Kind, "resource": in.Resource, "client": in.Client, "col": auth.Collection().Id, "id": auth.Id, "now": now.UnixMilli(), "until": now.Add(30 * time.Second).UnixMilli()}
	err := e.App.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`DELETE FROM _nb_presence_lease WHERE expires <= {:now}`).Bind(args).Execute(); err != nil {
			return err
		}
		if in.Release {
			_, err := tx.DB().NewQuery(`DELETE FROM _nb_presence_lease WHERE room={:room} AND kind={:kind} AND resource={:resource} AND client={:client} AND actor_col={:col} AND actor_id={:id}`).Bind(args).Execute()
			return err
		}
		if in.Kind == "lock" {
			var row lease
			err := tx.DB().NewQuery(`SELECT client,actor_col,actor_id,expires FROM _nb_presence_lease WHERE room={:room} AND kind={:kind} AND resource={:resource} AND client!={:client} LIMIT 1`).Bind(args).One(&row)
			if err == nil {
				record, rerr := tx.FindRecordById(row.Collection, row.ID)
				if rerr == nil && roomAllowed(tx, room, record) {
					return router.NewApiError(http.StatusConflict, "Resource already has a lock.", nil)
				}
				if rerr != nil && !errors.Is(rerr, sql.ErrNoRows) {
					return rerr
				}
				args["former"] = row.Client
				if _, err := tx.DB().NewQuery(`DELETE FROM _nb_presence_lease WHERE room={:room} AND kind={:kind} AND resource={:resource} AND client={:former}`).Bind(args).Execute(); err != nil {
					return err
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		var count int
		if err := tx.DB().NewQuery(`SELECT COUNT(*) FROM _nb_presence_lease WHERE room={:room} AND actor_col={:col} AND actor_id={:id} AND NOT (kind={:kind} AND resource={:resource} AND client={:client})`).Bind(args).Row(&count); err != nil {
			return err
		}
		if count >= 20 {
			return e.BadRequestError("Too many active leases.", nil)
		}
		_, err := tx.DB().NewQuery(`INSERT INTO _nb_presence_lease VALUES({:room},{:kind},{:resource},{:client},{:col},{:id},{:until})
   ON CONFLICT(room,kind,resource,client) DO UPDATE SET expires=excluded.expires`).Bind(args).Execute()
		return err
	})
	if err != nil {
		return err
	}
	if p.quietCleanup != nil {
		p.quietCleanup()
	}
	if in.Release {
		return e.NoContent(http.StatusNoContent)
	}
	return e.JSON(http.StatusOK, map[string]any{"expiresMs": args["until"]})
}

func (p *plugin) getLeases(e *core.RequestEvent) error {
	room := findRoom(e.App, e.Request.PathValue("room"))
	if !roomAllowed(e.App, room, e.Auth) {
		return e.ForbiddenError("Room access denied.", nil)
	}
	kind, resource := e.Request.PathValue("kind"), e.Request.PathValue("resource")
	if !leaseValid(kind, resource) {
		return e.BadRequestError("Invalid lease type or resource.", nil)
	}
	var rows []lease
	if err := e.App.DB().NewQuery(`SELECT client,actor_col,actor_id,expires FROM _nb_presence_lease WHERE room={:room} AND kind={:kind} AND resource={:resource} AND expires > {:now} ORDER BY expires DESC LIMIT 200`).Bind(dbx.Params{"room": room.Id, "kind": kind, "resource": resource, "now": time.Now().UTC().UnixMilli()}).All(&rows); err != nil {
		return err
	}
	visible := []lease{}
	for _, row := range rows {
		r, err := e.App.FindRecordById(row.Collection, row.ID)
		if err == nil && roomAllowed(e.App, room, r) {
			row.Collection = r.Collection().Name
			visible = append(visible, row)
		}
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(http.StatusOK, map[string]any{"items": visible})
}
