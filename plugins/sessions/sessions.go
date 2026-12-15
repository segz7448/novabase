// Package sessions adds server-side session management on top of NovaBase's
// stateless auth tokens. Every successful auth (any method) is recorded as a
// row in a system "_sessions" collection and the issued token is re-minted
// with a "sid" claim pointing at that row. Token refreshes keep the same
// session. Revoking a session (by the owner or a superuser) rejects every
// token carrying its sid on the next request.
//
// Endpoints:
//
//	GET    /api/sessions            caller's own sessions (auth required)
//	DELETE /api/sessions/{id}       revoke one of the caller's sessions
//	GET    /api/sessions/admin      all sessions (superuser)
//	DELETE /api/sessions/admin/{id} revoke any session (superuser)
//
// Tokens issued before the feature was enabled (no sid claim), impersonate
// tokens and static API tokens are not session-tracked and pass through.
package sessions

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/security"
	"github.com/segz7448/novabase/tools/types"
)

// Base is the URL prefix of the session endpoints.
const Base = "/api/sessions"

// CollectionName is the system collection that stores session rows.
const CollectionName = "_sessions"

const realtimeSessionKey = "nova-session-id"

// Register binds the collection bootstrap, the auth hook and the endpoints.
func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return ensureCollection(app)
	})

	app.OnRecordAuthRequest().Bind(&hook.Handler[*core.RecordAuthRequestEvent]{
		Id:   "novaSessionsTrack",
		Func: track,
	})

	app.OnServe().Bind(&hook.Handler[*core.ServeEvent]{Func: func(e *core.ServeEvent) error {
		e.Router.Bind(&hook.Handler[*core.RequestEvent]{
			Id:       "novaSessionsGuard",
			Priority: apis.DefaultLoadAuthTokenMiddlewarePriority + 1,
			Func:     guard,
		})
		e.Router.GET(Base, listOwn).Bind(apis.RequireAuth())
		e.Router.DELETE(Base+"/{id}", revokeOwn).Bind(apis.RequireAuth())
		e.Router.GET(Base+"/admin", listAdmin).Bind(apis.RequireSuperuserAuth())
		e.Router.DELETE(Base+"/admin/{id}", revokeAdmin).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	}})
	app.OnRealtimeSubscribeRequest().BindFunc(func(e *core.RealtimeSubscribeRequestEvent) error {
		previous := e.Client.Get(realtimeSessionKey)
		e.Client.Set(realtimeSessionKey, currentSid(e.RequestEvent))
		if err := e.Next(); err != nil {
			e.Client.Set(realtimeSessionKey, previous)
			return err
		}
		return nil
	})
	app.OnRealtimeMessageSend().BindFunc(func(e *core.RealtimeMessageEvent) error {
		sid, _ := e.Client.Get(realtimeSessionKey).(string)
		if sid != "" {
			auth, _ := e.Client.Get(apis.RealtimeClientAuthKey).(*core.Record)
			if !validSession(e.App, sid, auth) {
				return errors.New("session is no longer active")
			}
		}
		return e.Next()
	})
}

func ensureCollection(app core.App) error {
	if col, err := app.FindCollectionByNameOrId(CollectionName); err == nil {
		if !col.IsBase() || !col.System || col.ListRule != nil || col.ViewRule != nil || col.CreateRule != nil || col.UpdateRule != nil || col.DeleteRule != nil || col.Fields.GetByName("ownerCollection") == nil {
			return errors.New("reserved _sessions collection has an incompatible schema or access policy")
		}
		return nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	col := core.NewCollection("base", CollectionName)
	col.System = true
	col.Fields.Add(
		&core.TextField{Name: "record", Required: true},
		&core.TextField{Name: "collection", Required: true},
		&core.TextField{Name: "ownerCollection", Required: true},
		&core.TextField{Name: "ip"},
		&core.TextField{Name: "agent"},
		&core.DateField{Name: "expires"},
		&core.BoolField{Name: "revoked"},
		&core.AutodateField{Name: "created", OnCreate: true},
		&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
	)
	col.Indexes = append(col.Indexes,
		"CREATE INDEX idx_sessions_record ON "+CollectionName+" (ownerCollection, record)",
	)
	return app.Save(col)
}

func authHeader(e *core.RequestEvent) string {
	token := e.Request.Header.Get("Authorization")
	if len(token) > 7 && strings.EqualFold(token[:7], "Bearer ") {
		return token[7:]
	}
	return token
}

func track(e *core.RecordAuthRequestEvent) error {
	if e.Written() {
		return e.Next()
	}
	claims, err := security.ParseUnverifiedJWT(e.Token)
	if err != nil {
		return e.InternalServerError("Could not prepare the login session.", err)
	}
	if claims[core.TokenClaimRefreshable] != true {
		return e.Next()
	} // static and impersonation tokens
	exp, err := claims.GetExpirationTime()
	if err != nil || exp == nil || !time.Now().Before(exp.Time) {
		return e.InternalServerError("Could not prepare the login session.", err)
	}
	record, col := e.Record, e.Record.Collection()
	sid := ""
	if e.AuthMethod == "" && e.Auth != nil && e.Auth.Id == record.Id && e.Auth.Collection().Id == col.Id {
		sid = currentSid(e.RequestEvent)
	}
	created := sid == ""
	if sid != "" {
		// Change only metadata and never clear a concurrent revocation.
		result, err := e.App.DB().NewQuery(`UPDATE _sessions SET expires = MAX(expires, {:expires}), updated = {:updated}
			WHERE id = {:id} AND record = {:record} AND ownerCollection = {:collection} AND revoked = 0 AND expires > {:updated}`).Bind(dbx.Params{
			"id": sid, "record": record.Id, "collection": col.Id,
			"expires": exp.Time.UTC().Format(types.DefaultDateLayout), "updated": time.Now().UTC().Format(types.DefaultDateLayout),
		}).Execute()
		if err != nil {
			return e.InternalServerError("Could not refresh the session.", err)
		}
		n, err := result.RowsAffected()
		if err != nil || n != 1 {
			return e.UnauthorizedError("The session is no longer active.", err)
		}
	} else {
		schema, err := e.App.FindCollectionByNameOrId(CollectionName)
		if err != nil {
			return e.InternalServerError("Could not open the session store.", err)
		}
		session := core.NewRecord(schema)
		session.Set("record", record.Id)
		session.Set("collection", col.Name)
		session.Set("ownerCollection", col.Id)
		session.Set("expires", exp.Time)
		session.Set("ip", e.RealIP())
		agent := []rune(e.Request.UserAgent())
		session.Set("agent", string(agent[:min(len(agent), 200)]))
		if err := e.App.Save(session); err != nil {
			return e.InternalServerError("Could not create the login session.", err)
		}
		sid = session.Id
	}
	claims["sid"] = sid
	token, err := security.NewJWT(claims, record.TokenKey()+col.AuthToken.Secret, time.Until(exp.Time))
	if err != nil {
		if created {
			_, _ = e.App.DB().Delete(CollectionName, dbx.HashExp{"id": sid}).Execute()
		}
		return e.InternalServerError("Could not sign the login session.", err)
	}
	e.Token = token
	if err := e.Next(); err != nil {
		// A challenge or failed response never leaves a new session marked active.
		if created {
			_, _ = e.App.DB().Delete(CollectionName, dbx.HashExp{"id": sid}).Execute()
		}
		return err
	}
	return nil
}

func validSession(app core.App, sid string, auth *core.Record) bool {
	if auth == nil {
		return false
	}
	session, err := findSession(app, sid)
	return err == nil && !session.GetBool("revoked") && session.GetString("record") == auth.Id &&
		session.GetString("ownerCollection") == auth.Collection().Id && time.Now().Before(session.GetDateTime("expires").Time())
}

func guard(e *core.RequestEvent) error {
	if e.Auth != nil {
		if sid := currentSid(e); sid != "" && !validSession(e.App, sid, e.Auth) {
			return e.UnauthorizedError("The session is no longer active.", nil)
		}
	}
	return e.Next()
}

func findSession(app core.App, id string) (*core.Record, error) {
	col, err := app.FindCollectionByNameOrId(CollectionName)
	if err != nil {
		return nil, err
	}
	return app.FindRecordById(col, id)
}

func sessionJSON(session *core.Record, currentSid string) map[string]any {
	return map[string]any{
		"id":         session.Id,
		"record":     session.GetString("record"),
		"collection": session.GetString("collection"),
		"ip":         session.GetString("ip"),
		"agent":      session.GetString("agent"),
		"created":    session.GetDateTime("created"),
		"expires":    session.GetDateTime("expires"),
		"revoked":    session.GetBool("revoked"),
		"current":    session.Id == currentSid,
	}
}

func currentSid(e *core.RequestEvent) string {
	token := authHeader(e)
	claims, _ := security.ParseUnverifiedJWT(token)
	sid, _ := claims["sid"].(string)
	return sid
}

func querySessions(e *core.RequestEvent, exprs ...dbx.Expression) ([]*core.Record, error) {
	col, err := e.App.FindCollectionByNameOrId(CollectionName)
	if err != nil {
		return nil, err
	}
	q := e.App.RecordQuery(col).OrderBy("created DESC", "id DESC").Limit(200)
	for _, ex := range exprs {
		q.AndWhere(ex)
	}
	var records []*core.Record
	err = q.All(&records)
	return records, err
}

func listOwn(e *core.RequestEvent) error {
	sessions, err := querySessions(e, dbx.HashExp{"record": e.Auth.Id, "ownerCollection": e.Auth.Collection().Id})
	if err != nil {
		return e.InternalServerError("Could not list sessions.", err)
	}
	items := make([]map[string]any, len(sessions))
	sid := currentSid(e)
	for i, s := range sessions {
		items[i] = sessionJSON(s, sid)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func revokeOwn(e *core.RequestEvent) error {
	session, err := findSession(e.App, e.Request.PathValue("id"))
	if err != nil || session.GetString("record") != e.Auth.Id || session.GetString("ownerCollection") != e.Auth.Collection().Id {
		return e.NotFoundError("Session not found.", nil)
	}
	session.Set("revoked", true)
	if err := e.App.Save(session); err != nil {
		return e.InternalServerError("Failed to revoke the session.", err)
	}
	return e.NoContent(http.StatusNoContent)
}

func listAdmin(e *core.RequestEvent) error {
	var exprs []dbx.Expression
	if record := e.Request.URL.Query().Get("record"); record != "" {
		exprs = append(exprs, dbx.HashExp{"record": record})
	}
	sessions, err := querySessions(e, exprs...)
	if err != nil {
		return e.InternalServerError("Could not list sessions.", err)
	}
	items := make([]map[string]any, len(sessions))
	for i, s := range sessions {
		items[i] = sessionJSON(s, currentSid(e))
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func revokeAdmin(e *core.RequestEvent) error {
	session, err := findSession(e.App, e.Request.PathValue("id"))
	if err != nil {
		return e.NotFoundError("Session not found.", nil)
	}
	session.Set("revoked", true)
	if err := e.App.Save(session); err != nil {
		return e.InternalServerError("Failed to revoke the session.", err)
	}
	return e.NoContent(http.StatusNoContent)
}
