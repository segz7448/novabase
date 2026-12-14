// Package workspaces provides a separate tenant store with explicit membership.
package workspaces

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/security"
)

const maxMembers = 250
const maxDocs = 1000
const maxInvites = 50

var tokenID = regexp.MustCompile(`^[0-9A-Za-z]{24}$`)
var inviteID = regexp.MustCompile(`^[0-9A-Za-z]{48}$`)
var errCapacity = errors.New("workspace capacity reached")
var errConflict = errors.New("workspace state changed")

func Register(app core.App, allowSelfSignup bool) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		for _, sql := range []string{
			`CREATE TABLE IF NOT EXISTS _nb_workspaces(id TEXT PRIMARY KEY, name TEXT NOT NULL, created INTEGER NOT NULL)`,
			`CREATE TABLE IF NOT EXISTS _nb_workspace_members(workspace TEXT NOT NULL, auth TEXT NOT NULL, account TEXT NOT NULL, level TEXT NOT NULL CHECK(level IN ('owner','admin','editor','viewer')),PRIMARY KEY(workspace,auth,account),FOREIGN KEY(workspace) REFERENCES _nb_workspaces(id) ON DELETE CASCADE)`,
			`CREATE INDEX IF NOT EXISTS _nb_members_by_account ON _nb_workspace_members(auth,account,workspace)`,
			`CREATE TABLE IF NOT EXISTS _nb_workspace_invites(workspace TEXT NOT NULL, digest TEXT NOT NULL UNIQUE, id TEXT NOT NULL UNIQUE, auth TEXT NOT NULL, account TEXT NOT NULL, level TEXT NOT NULL, expires INTEGER NOT NULL, created INTEGER NOT NULL, FOREIGN KEY(workspace) REFERENCES _nb_workspaces(id) ON DELETE CASCADE)`,
			`CREATE INDEX IF NOT EXISTS _nb_invites_by_workspace ON _nb_workspace_invites(workspace,expires)`,
			`CREATE TABLE IF NOT EXISTS _nb_workspace_docs(workspace TEXT NOT NULL,id TEXT NOT NULL,key TEXT NOT NULL,body TEXT NOT NULL,revision TEXT NOT NULL,updated INTEGER NOT NULL,PRIMARY KEY(workspace,id),UNIQUE(workspace,key),FOREIGN KEY(workspace) REFERENCES _nb_workspaces(id) ON DELETE CASCADE)`,
			`CREATE TABLE IF NOT EXISTS _nb_workspace_files(workspace TEXT NOT NULL,id TEXT NOT NULL, name TEXT NOT NULL,data BLOB NOT NULL,created INTEGER NOT NULL,PRIMARY KEY(workspace,id),FOREIGN KEY(workspace) REFERENCES _nb_workspaces(id) ON DELETE CASCADE)`,
		} {
			if _, err := e.App.DB().NewQuery(sql).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		g := e.Router.Group("/api/novabase/workspaces").Bind(apis.RequireAuth())
		g.GET("", list)
		g.POST("", create(allowSelfSignup)).Bind(apis.BodyLimit(4096))
		g.POST("/join", join).Bind(apis.BodyLimit(2048))
		g.GET("/{workspace}", detail)
		g.PATCH("/{workspace}", rename).Bind(apis.BodyLimit(4096))
		g.DELETE("/{workspace}", removeWorkspace)
		g.GET("/{workspace}/members", members)
		g.PATCH("/{workspace}/members/{auth}/{account}", roleEdit).Bind(apis.BodyLimit(2048))
		g.DELETE("/{workspace}/members/{auth}/{account}", removeMember)
		g.GET("/{workspace}/invites", invites)
		g.POST("/{workspace}/invites", invite).Bind(apis.BodyLimit(4096))
		g.DELETE("/{workspace}/invites/{invite}", revoke)
		g.GET("/{workspace}/documents", documents)
		g.POST("/{workspace}/documents", writeDoc).Bind(apis.BodyLimit(96 << 10))
		g.GET("/{workspace}/documents/{document}", document)
		g.PATCH("/{workspace}/documents/{document}", writeDoc).Bind(apis.BodyLimit(96 << 10))
		g.DELETE("/{workspace}/documents/{document}", deleteDoc)
		g.GET("/{workspace}/files", files)
		g.POST("/{workspace}/files", upload).Bind(apis.BodyLimit(1 << 20))
		g.GET("/{workspace}/files/{file}", download)
		g.DELETE("/{workspace}/files/{file}", deleteFile)
		return e.Next()
	})
	// Remove revoked principals in the same transaction as account or auth collection deletion.
	app.OnRecordDelete().BindFunc(func(e *core.RecordEvent) error {
		c := e.Record.Collection()
		if !c.IsAuth() || c.Name == core.CollectionNameSuperusers {
			return e.Next()
		}
		app := e.App
		return app.RunInTransaction(func(tx core.App) error {
			if err := removePrincipal(tx, dbx.HashExp{"auth": c.Id, "account": e.Record.Id}); err != nil {
				return err
			}
			e.App = tx
			defer func() { e.App = app }()
			return e.Next()
		})
	})
	app.OnCollectionDelete().BindFunc(func(e *core.CollectionEvent) error {
		c := e.Collection
		if !c.IsAuth() || c.Name == core.CollectionNameSuperusers {
			return e.Next()
		}
		app := e.App
		return app.RunInTransaction(func(tx core.App) error {
			if err := removePrincipal(tx, dbx.HashExp{"auth": c.Id}); err != nil {
				return err
			}
			e.App = tx
			defer func() { e.App = app }()
			return e.Next()
		})
	})
}

func removePrincipal(tx core.App, filter dbx.Expression) error {
	for _, table := range []string{"_nb_workspace_members", "_nb_workspace_invites"} {
		if _, err := tx.DB().Delete(table, filter).Execute(); err != nil {
			return err
		}
	}
	return nil // ownerless workspaces are private until platform admin appoints an owner
}
func accountKey(e *core.RequestEvent) dbx.Params {
	return dbx.Params{"w": e.Request.PathValue("workspace"), "a": e.Auth.Collection().Id, "u": e.Auth.Id}
}
func rank(level string) int {
	switch level {
	case "owner":
		return 4
	case "admin":
		return 3
	case "editor":
		return 2
	case "viewer":
		return 1
	}
	return 0
}
func level(tx core.App, e *core.RequestEvent, min int) (string, error) {
	id := e.Request.PathValue("workspace")
	if !tokenID.MatchString(id) {
		return "", e.NotFoundError("", nil)
	}
	var result string
	if e.HasSuperuserAuth() {
		if err := tx.DB().NewQuery(`SELECT id FROM _nb_workspaces WHERE id={:w}`).Bind(accountKey(e)).Row(&result); err != nil {
			return "", notFound(e, err)
		}
		return "owner", nil
	}
	err := tx.DB().NewQuery(`SELECT m.level FROM _nb_workspace_members m WHERE workspace={:w} AND auth={:a} AND account={:u} AND EXISTS (SELECT 1 FROM _nb_workspace_members o WHERE o.workspace=m.workspace AND o.level='owner')`).Bind(accountKey(e)).Row(&result)
	if err != nil {
		return "", notFound(e, err)
	}
	if rank(result) < min {
		return "", e.ForbiddenError("The workspace role cannot perform this action.", nil)
	}
	return result, nil
}
func notFound(e *core.RequestEvent, err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("", nil)
	}
	return err
}
func noStore(e *core.RequestEvent) {
	e.Response.Header().Set("Cache-Control", "private, no-store")
	e.Response.Header().Set("X-Content-Type-Options", "nosniff")
}
func withWrite(e *core.RequestEvent, minimum int, fn func(core.App, string) error) error {
	noStore(e)
	err := e.App.RunInTransaction(func(tx core.App) error {
		who, err := level(tx, e, minimum)
		if err != nil {
			return err
		}
		return fn(tx, who)
	})
	switch {
	case errors.Is(err, errCapacity):
		return e.Error(409, "Workspace limit reached.", nil)
	case errors.Is(err, errConflict):
		return e.Error(409, "Workspace state changed; reload it and review again.", nil)
	default:
		return notFound(e, err)
	}
}

type workspace struct {
	ID      string `db:"id" json:"id"`
	Name    string `db:"name" json:"name"`
	Created int64  `db:"created" json:"createdAt"`
	Role    string `db:"level" json:"role"`
}

func list(e *core.RequestEvent) error {
	noStore(e)
	out := []workspace{}
	stmt := `SELECT w.id,w.name,w.created,m.level FROM _nb_workspaces w JOIN _nb_workspace_members m ON w.id=m.workspace WHERE m.auth={:a} AND m.account={:u} AND EXISTS (SELECT 1 FROM _nb_workspace_members o WHERE o.workspace=w.id AND o.level='owner') ORDER BY w.id LIMIT 250`
	params := accountKey(e)
	if e.HasSuperuserAuth() {
		stmt = `SELECT id,name,created,'platform-admin' AS level FROM _nb_workspaces ORDER BY id LIMIT 250`
		params = dbx.Params{}
	}
	if err := e.App.DB().NewQuery(stmt).Bind(params).All(&out); err != nil {
		return err
	}
	return e.JSON(200, map[string]any{"workspaces": out})
}
func principal(app core.App, auth, account string) bool {
	c, err := app.FindCachedCollectionByNameOrId(auth)
	if err != nil || c.Id != auth || !c.IsAuth() || c.Name == core.CollectionNameSuperusers {
		return false
	}
	_, err = app.FindRecordById(c, account)
	return err == nil
}
func create(self bool) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		noStore(e)
		var in struct {
			Name    string `json:"name"`
			Auth    string `json:"authCollection"`
			Account string `json:"account"`
		}
		if e.BindBody(&in) != nil || len(strings.TrimSpace(in.Name)) == 0 || len(in.Name) > 120 {
			return e.BadRequestError("A workspace name is required.", nil)
		}
		if !e.HasSuperuserAuth() {
			if !self {
				return e.ForbiddenError("A platform administrator must create workspaces.", nil)
			}
			in.Auth, in.Account = e.Auth.Collection().Id, e.Auth.Id
		}
		id := security.RandomString(24)
		err := e.App.RunInTransaction(func(tx core.App) error {
			if !principal(tx, in.Auth, in.Account) {
				return e.BadRequestError("Select a valid app account as owner.", nil)
			}
			var n int
			if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_workspaces`).Row(&n); err != nil {
				return err
			}
			if n >= 250 {
				return errCapacity
			}
			a := dbx.Params{"w": id, "n": strings.TrimSpace(in.Name), "a": in.Auth, "u": in.Account, "t": time.Now().UnixMilli()}
			if _, err := tx.DB().NewQuery(`INSERT INTO _nb_workspaces VALUES ({:w},{:n},{:t})`).Bind(a).Execute(); err != nil {
				return err
			}
			_, err := tx.DB().NewQuery(`INSERT INTO _nb_workspace_members VALUES ({:w},{:a},{:u},'owner')`).Bind(a).Execute()
			return err
		})
		if errors.Is(err, errCapacity) {
			return e.Error(409, "Server workspace limit reached.", nil)
		}
		if err != nil {
			return err
		}
		return e.JSON(201, map[string]string{"id": id})
	}
}
func detail(e *core.RequestEvent) error {
	noStore(e)
	var w workspace
	err := e.App.RunInTransaction(func(tx core.App) error {
		who, err := level(tx, e, 1)
		if err != nil {
			return err
		}
		w.Role = who
		return tx.DB().NewQuery(`SELECT id,name,created FROM _nb_workspaces WHERE id={:w}`).Bind(accountKey(e)).One(&w)
	})
	if err != nil {
		return notFound(e, err)
	}
	return e.JSON(200, w)
}
func rename(e *core.RequestEvent) error {
	var in struct {
		Name string `json:"name"`
	}
	if e.BindBody(&in) != nil || len(strings.TrimSpace(in.Name)) == 0 || len(in.Name) > 120 {
		return e.BadRequestError("A workspace name is required.", nil)
	}
	err := withWrite(e, 3, func(tx core.App, _ string) error {
		a := accountKey(e)
		a["n"] = strings.TrimSpace(in.Name)
		_, err := tx.DB().NewQuery(`UPDATE _nb_workspaces SET name={:n} WHERE id={:w}`).Bind(a).Execute()
		return err
	})
	if err != nil {
		return err
	}
	return e.NoContent(204)
}
func removeWorkspace(e *core.RequestEvent) error {
	err := withWrite(e, 4, func(tx core.App, _ string) error {
		_, err := tx.DB().NewQuery(`DELETE FROM _nb_workspaces WHERE id={:w}`).Bind(accountKey(e)).Execute()
		return err
	})
	if err != nil {
		return err
	}
	return e.NoContent(204)
}

type member struct {
	Auth    string `db:"auth" json:"authCollection"`
	Account string `db:"account" json:"account"`
	Level   string `db:"level" json:"role"`
}

func members(e *core.RequestEvent) error {
	noStore(e)
	out := []member{}
	err := e.App.RunInTransaction(func(tx core.App) error {
		if _, err := level(tx, e, 3); err != nil {
			return err
		}
		return tx.DB().NewQuery(`SELECT auth,account,level FROM _nb_workspace_members WHERE workspace={:w} ORDER BY auth,account LIMIT 250`).Bind(accountKey(e)).All(&out)
	})
	if err != nil {
		return err
	}
	return e.JSON(200, map[string]any{"members": out})
}
func roleEdit(e *core.RequestEvent) error {
	var in struct {
		Role string `json:"role"`
	}
	if e.BindBody(&in) != nil || rank(in.Role) == 0 {
		return e.BadRequestError("Supply a valid workspace role.", nil)
	}
	return editMember(e, in.Role)
}
func removeMember(e *core.RequestEvent) error { return editMember(e, "") }
func editMember(e *core.RequestEvent, newRole string) error {
	err := withWrite(e, 3, func(tx core.App, who string) error {
		a := accountKey(e)
		a["ma"], a["mu"], a["role"] = e.Request.PathValue("auth"), e.Request.PathValue("account"), newRole
		var current string
		err := tx.DB().NewQuery(`SELECT level FROM _nb_workspace_members WHERE workspace={:w} AND auth={:ma} AND account={:mu}`).Bind(a).Row(&current)
		if errors.Is(err, sql.ErrNoRows) && e.HasSuperuserAuth() && newRole == "owner" {
			if !principal(tx, a["ma"].(string), a["mu"].(string)) {
				return e.BadRequestError("Select a valid owner account.", nil)
			}
			var n int
			if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_workspace_members WHERE workspace={:w}`).Bind(a).Row(&n); err != nil {
				return err
			}
			if n >= maxMembers {
				return errCapacity
			}
			_, err := tx.DB().NewQuery(`INSERT INTO _nb_workspace_members VALUES ({:w},{:ma},{:mu},'owner')`).Bind(a).Execute()
			return err
		}
		if err != nil {
			return err
		}
		if rank(who) < rank("owner") && (rank(current) >= 3 || rank(newRole) >= 3) {
			return e.ForbiddenError("Only a workspace owner can change an owner or admin role.", nil)
		}
		if current == "owner" && newRole != "owner" {
			var n int
			if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_workspace_members WHERE workspace={:w} AND level='owner'`).Bind(a).Row(&n); err != nil {
				return err
			}
			if n <= 1 {
				return errConflict
			}
		}
		query := `UPDATE _nb_workspace_members SET level={:role} WHERE workspace={:w} AND auth={:ma} AND account={:mu}`
		if newRole == "" {
			query = `DELETE FROM _nb_workspace_members WHERE workspace={:w} AND auth={:ma} AND account={:mu}`
		}
		_, err = tx.DB().NewQuery(query).Bind(a).Execute()
		return err
	})
	if err != nil {
		return err
	}
	return e.NoContent(204)
}

func hash(raw string) string { h := sha256.Sum256([]byte(raw)); return hex.EncodeToString(h[:]) }

type safeInvite struct {
	ID      string `db:"id" json:"id"`
	Auth    string `db:"auth" json:"authCollection"`
	Account string `db:"account" json:"account"`
	Role    string `db:"level" json:"role"`
	Expires int64  `db:"expires" json:"expiresAt"`
}

func invites(e *core.RequestEvent) error {
	noStore(e)
	out := []safeInvite{}
	err := e.App.RunInTransaction(func(tx core.App) error {
		if _, err := level(tx, e, 3); err != nil {
			return err
		}
		a := accountKey(e)
		a["now"] = time.Now().UnixMilli()
		return tx.DB().NewQuery(`SELECT id,auth,account,level,expires FROM _nb_workspace_invites WHERE workspace={:w} AND expires>{:now} ORDER BY created DESC LIMIT 50`).Bind(a).All(&out)
	})
	if err != nil {
		return err
	}
	return e.JSON(200, map[string]any{"invites": out})
}
func invite(e *core.RequestEvent) error {
	var in struct {
		Auth    string `json:"authCollection"`
		Account string `json:"account"`
		Role    string `json:"role"`
		Hours   int    `json:"hours"`
	}
	if e.BindBody(&in) != nil || rank(in.Role) == 0 || rank(in.Role) > 3 || in.Hours < 1 || in.Hours > 168 {
		return e.BadRequestError("Choose an app account, role and lifetime from 1 to 168 hours.", nil)
	}
	raw, id := security.RandomString(48), security.RandomString(24)
	end := time.Now().Add(time.Duration(in.Hours) * time.Hour).UnixMilli()
	err := withWrite(e, 3, func(tx core.App, who string) error {
		if rank(who) <= rank(in.Role) {
			return e.ForbiddenError("Your role cannot invite at that level.", nil)
		}
		if !principal(tx, in.Auth, in.Account) {
			return e.BadRequestError("Invite a valid app account.", nil)
		}
		a := accountKey(e)
		a["now"], a["digest"], a["id"], a["targetAuth"], a["targetAccount"], a["role"], a["end"] = time.Now().UnixMilli(), hash(raw), id, in.Auth, in.Account, in.Role, end
		if _, err := tx.DB().NewQuery(`DELETE FROM _nb_workspace_invites WHERE workspace={:w} AND expires<={:now}`).Bind(a).Execute(); err != nil {
			return err
		}
		var n int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_workspace_invites WHERE workspace={:w}`).Bind(a).Row(&n); err != nil {
			return err
		}
		if n >= maxInvites {
			return errCapacity
		}
		_, err := tx.DB().NewQuery(`INSERT INTO _nb_workspace_invites VALUES ({:w},{:digest},{:id},{:targetAuth},{:targetAccount},{:role},{:end},{:now})`).Bind(a).Execute()
		return err
	})
	if err != nil {
		return err
	}
	return e.JSON(201, map[string]any{"id": id, "code": raw, "expiresAt": end})
}
func revoke(e *core.RequestEvent) error {
	err := withWrite(e, 3, func(tx core.App, who string) error {
		a := accountKey(e)
		a["id"] = e.Request.PathValue("invite")
		if who == "owner" {
			a["admin"] = 1
		} else {
			a["admin"] = 0
		}
		q, err := tx.DB().NewQuery(`DELETE FROM _nb_workspace_invites WHERE workspace={:w} AND id={:id} AND (level!='admin' OR {:admin}=1)`).Bind(a).Execute()
		if err != nil {
			return err
		}
		n, err := q.RowsAffected()
		if err == nil && n == 0 {
			return sql.ErrNoRows
		}
		return err
	})
	if err != nil {
		return err
	}
	return e.NoContent(204)
}
func join(e *core.RequestEvent) error {
	noStore(e)
	var in struct {
		Code string `json:"code"`
	}
	if e.BindBody(&in) != nil || !inviteID.MatchString(in.Code) {
		return e.BadRequestError("Supply a workspace invite code.", nil)
	}
	var id string
	err := e.App.RunInTransaction(func(tx core.App) error {
		a := accountKey(e)
		a["hash"], a["now"] = hash(in.Code), time.Now().UnixMilli()
		var grant struct {
			Workspace string `db:"workspace"`
			Level     string `db:"level"`
		}
		if err := tx.DB().NewQuery(`SELECT i.workspace,i.level FROM _nb_workspace_invites i WHERE digest={:hash} AND auth={:a} AND account={:u} AND expires>{:now} AND EXISTS(SELECT 1 FROM _nb_workspace_members o WHERE o.workspace=i.workspace AND o.level='owner')`).Bind(a).One(&grant); err != nil {
			return err
		}
		a["workspace"], a["role"] = grant.Workspace, grant.Level
		var n int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_workspace_members WHERE workspace={:workspace}`).Bind(a).Row(&n); err != nil {
			return err
		}
		if n >= maxMembers {
			return errCapacity
		}
		// Repeated invites never overwrite existing roles.
		if _, err := tx.DB().NewQuery(`INSERT INTO _nb_workspace_members VALUES ({:workspace},{:a},{:u},{:role}) ON CONFLICT DO NOTHING`).Bind(a).Execute(); err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery(`DELETE FROM _nb_workspace_invites WHERE digest={:hash}`).Bind(a).Execute(); err != nil {
			return err
		}
		id = grant.Workspace
		return nil
	})
	if errors.Is(err, errCapacity) {
		return e.Error(409, "This workspace has reached its member limit.", nil)
	}
	if err != nil {
		return notFound(e, err)
	}
	return e.JSON(200, map[string]string{"workspaceId": id})
}

// Storage routes are isolated from ordinary records; every read uses a workspace
// membership check and data query in the same transaction.
