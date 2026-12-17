package push

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
)

const projectTable = "_nb_messaging_projects"
const credentialTable = "_nb_messaging_credentials"

var androidIdentifier = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)
var iosIdentifier = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)

func initProjects(app core.App) error {
	return app.RunInTransaction(func(tx core.App) error {
		_, err := tx.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_messaging_projects (
      id TEXT PRIMARY KEY,name TEXT NOT NULL,auth TEXT NOT NULL,vapid_key TEXT NOT NULL,created INTEGER NOT NULL);
    CREATE TABLE IF NOT EXISTS _nb_messaging_credentials (
      id TEXT PRIMARY KEY,project TEXT NOT NULL,name TEXT NOT NULL,hash TEXT NOT NULL,
      created INTEGER NOT NULL,revoked INTEGER,last_used INTEGER);`).Execute()
		if err != nil {
			return err
		}
		for _, table := range []string{messagingApps, campaignTable} {
			var cols []struct {
				Name string `db:"name"`
			}
			if err := tx.DB().NewQuery("PRAGMA table_info(" + table + ")").All(&cols); err != nil {
				return err
			}
			found := false
			for _, col := range cols {
				if col.Name == "project" {
					found = true
					break
				}
			}
			if !found {
				if _, err := tx.DB().NewQuery("ALTER TABLE " + table + " ADD COLUMN project TEXT NOT NULL DEFAULT ''").Execute(); err != nil {
					return err
				}
			}
		}
		var appColumns []struct {
			Name string `db:"name"`
		}
		if err := tx.DB().NewQuery("PRAGMA table_info(" + messagingApps + ")").All(&appColumns); err != nil {
			return err
		}
		platformIdentifier := false
		for _, c := range appColumns {
			if c.Name == "platform_identifier" {
				platformIdentifier = true
			}
		}
		if !platformIdentifier {
			if _, err := tx.DB().NewQuery("ALTER TABLE " + messagingApps + " ADD COLUMN platform_identifier TEXT NOT NULL DEFAULT ''").Execute(); err != nil {
				return err
			}
		}
		var keyColumns []struct {
			Name string `db:"name"`
		}
		if err := tx.DB().NewQuery("PRAGMA table_info(_nb_push_vapid_keys)").All(&keyColumns); err != nil {
			return err
		}
		owned := false
		for _, c := range keyColumns {
			if c.Name == "owner_project" {
				owned = true
			}
		}
		if !owned {
			if _, err := tx.DB().NewQuery("ALTER TABLE _nb_push_vapid_keys ADD COLUMN owner_project TEXT NOT NULL DEFAULT ''").Execute(); err != nil {
				return err
			}
		}
		_, err = tx.DB().NewQuery(`CREATE INDEX IF NOT EXISTS idx_nb_messaging_app_project ON _nb_push_apps(project);
   CREATE UNIQUE INDEX IF NOT EXISTS idx_nb_messaging_platform_id ON _nb_push_apps(project,platform,platform_identifier) WHERE project!='';
   CREATE INDEX IF NOT EXISTS idx_nb_messaging_campaign_project ON _nb_push_campaigns(project,created);
   CREATE INDEX IF NOT EXISTS idx_nb_messaging_credentials_project ON _nb_messaging_credentials(project);`).Execute()
		return err
	})
}

func registerProjectRoutes(e *core.ServeEvent) {
	r := e.Router
	r.GET(Base+"/projects", listProjectsHTTP).Bind(apis.RequireSuperuserAuth())
	r.POST(Base+"/projects", createProjectHTTP).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(4096))
	r.GET(Base+"/projects/{project}", getProjectHTTP).Bind(apis.RequireSuperuserAuth())
	r.POST(Base+"/projects/{project}/apps", createMessagingAppHTTP).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(4096))
	r.GET(Base+"/projects/{project}/apps/{app}/config", projectConfigHTTP).Bind(apis.RequireSuperuserAuth())
	r.GET(Base+"/apps/{app}/vapid-key", projectPublicKeyHTTP)
	r.POST(Base+"/projects/{project}/vapid/rotate", projectKeyRotateHTTP).Bind(apis.RequireSuperuserAuth())
	r.GET(Base+"/projects/{project}/credentials", listCredentialsHTTP).Bind(apis.RequireSuperuserAuth())
	r.POST(Base+"/projects/{project}/credentials", createCredentialHTTP).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(4096))
	r.DELETE(Base+"/projects/{project}/credentials/{credential}", revokeCredentialHTTP).Bind(apis.RequireSuperuserAuth())
	r.POST(Base+"/projects/{project}/send", projectSendHTTP).Bind(apis.BodyLimit(24 << 10))
}

type messagingProject struct {
	ID      string `db:"id" json:"id"`
	Name    string `db:"name" json:"name"`
	Auth    string `db:"auth" json:"collection"`
	VAPID   string `db:"vapid_key" json:"vapidPublicKey"`
	Created int64  `db:"created" json:"createdMs"`
	Apps    int    `db:"apps" json:"appCount,omitempty"`
}

const projectColumns = "id,name,auth,vapid_key,created"

func loadProject(app core.App, id string) (messagingProject, error) {
	var p messagingProject
	err := app.DB().NewQuery(`SELECT ` + projectColumns + ` FROM ` + projectTable + ` WHERE id={:id}`).Bind(dbx.Params{"id": id}).One(&p)
	return p, err
}
func makeProjectVapid(app core.App, projectID string) (string, error) {
	priv, err := generateVapid()
	if err != nil {
		return "", err
	}
	pub := encodePublic(&priv.PublicKey)
	_, err = app.DB().NewQuery(`INSERT INTO _nb_push_vapid_keys(public,private,retired,owner_project) VALUES({:pub},{:private},0,{:project})`).Bind(dbx.Params{"pub": pub, "project": projectID, "private": base64.RawURLEncoding.EncodeToString(priv.D.FillBytes(make([]byte, 32)))}).Execute()
	return pub, err
}
func createProjectHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var p messagingProject
	if e.BindBody(&p) != nil || !nativeID.MatchString(p.ID) || strings.TrimSpace(p.Name) == "" || len(p.Name) > 100 {
		return e.BadRequestError("Pass a project name, identifier, and auth collection.", nil)
	}
	col, err := e.App.FindCachedCollectionByNameOrId(p.Auth)
	if err != nil || !col.IsAuth() || col.Name == "_superusers" {
		return e.BadRequestError("Choose an app auth collection.", nil)
	}
	p.Auth = col.Id
	p.Name = strings.TrimSpace(p.Name)
	p.Created = time.Now().UnixMilli()
	err = e.App.RunInTransaction(func(tx core.App) error {
		var err error
		p.VAPID, err = makeProjectVapid(tx, p.ID)
		if err != nil {
			return err
		}
		res, err := tx.DB().NewQuery(`INSERT OR IGNORE INTO ` + projectTable + `(id,name,auth,vapid_key,created) VALUES({:id},{:name},{:auth},{:vapid},{:created})`).Bind(dbx.Params{"id": p.ID, "name": p.Name, "auth": p.Auth, "vapid": p.VAPID, "created": p.Created}).Execute()
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errConflict
		}
		return nil
	})
	if errors.Is(err, errConflict) {
		return router.NewApiError(http.StatusConflict, "That project ID is already in use.", nil)
	}
	if err != nil {
		return e.InternalServerError("Could not create project.", nil)
	}
	return e.JSON(201, p)
}
func listProjectsHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	rows := []messagingProject{}
	err := e.App.DB().NewQuery(`SELECT ` + projectColumns + `,(SELECT count(*) FROM ` + messagingApps + ` a WHERE a.project=p.id) AS apps FROM ` + projectTable + ` p ORDER BY created DESC,id LIMIT 200`).All(&rows)
	if err != nil {
		return e.InternalServerError("Could not load projects.", nil)
	}
	return e.JSON(200, map[string]any{"items": rows})
}
func getProjectHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	p, err := loadProject(e.App, e.Request.PathValue("project"))
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Project not found.", nil)
	}
	if err != nil {
		return e.InternalServerError("Could not load project.", nil)
	}
	rows := []messagingApp{}
	if err := e.App.DB().NewQuery(`SELECT id,name,auth,platform,created,project,platform_identifier FROM ` + messagingApps + ` WHERE project={:project} ORDER BY created DESC,id LIMIT 200`).Bind(dbx.Params{"project": p.ID}).All(&rows); err != nil {
		return e.InternalServerError("Could not load project apps.", nil)
	}
	return e.JSON(200, map[string]any{"project": p, "apps": rows})
}
func publicBaseURL(app core.App) (string, error) {
	u, err := url.Parse(app.Settings().Meta.AppURL)
	if err != nil || u.User != nil || u.Hostname() == "" || u.Fragment != "" || u.RawQuery != "" || !(u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")) {
		return "", errors.New("Set the public HTTPS app URL in NovaBase settings first.")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// The JSON/plist are public bootstrap data, not an identity or sending grant.
// Store messaging keys separately so an app can reconnect after key rotation.
func projectConfigHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	p, err := loadProject(e.App, e.Request.PathValue("project"))
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Project not found.", nil)
	}
	if err != nil {
		return e.InternalServerError("Could not load project.", nil)
	}
	m, err := loadMessagingApp(e.App, e.Request.PathValue("app"))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && m.Project != p.ID) {
		return e.NotFoundError("App not found in this project.", nil)
	}
	if err != nil {
		return e.InternalServerError("Could not load the app.", nil)
	}
	url, err := publicBaseURL(e.App)
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	col, err := e.App.FindCachedCollectionByNameOrId(p.Auth)
	if err != nil || !col.IsAuth() || col.Name == "_superusers" {
		return e.BadRequestError("The project's auth collection no longer exists.", nil)
	}
	paths := map[string]string{"inbox": inboxBase, "subscription": Base + "/subscriptions", "device": Base + "/devices", "receipt": Base + "/receipts", "vapidKey": Base + "/apps/" + m.ID + "/vapid-key", "topic": Base + "/topics"}
	switch m.Platform {
	case "android":
		e.Response.Header().Set("Content-Disposition", `attachment; filename="novabase-services.json"`)
		return e.JSON(200, map[string]any{"schema": "novabase.android.v1", "project_info": map[string]string{"project_id": p.ID, "server_url": url, "auth_collection": col.Name}, "client": []map[string]any{{"client_info": map[string]string{"app_id": m.ID, "package_name": m.Identifier}, "services": paths}}})
	case "ios":
		pairs := [][2]string{{"SCHEMA", "novabase.ios.v1"}, {"PROJECT_ID", p.ID}, {"APP_ID", m.ID}, {"BUNDLE_ID", m.Identifier}, {"SERVER_URL", url}, {"AUTH_COLLECTION", col.Name}, {"DEVICE_PATH", paths["device"]}, {"RECEIPT_PATH", paths["receipt"]}, {"INBOX_PATH", paths["inbox"]}}
		values := strings.Builder{}
		values.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n<plist version=\"1.0\"><dict>\n")
		for _, pair := range pairs {
			values.WriteString("<key>" + pair[0] + "</key><string>")
			_ = xml.EscapeText(&values, []byte(pair[1]))
			values.WriteString("</string>\n")
		}
		values.WriteString("</dict></plist>\n")
		e.Response.Header().Set("Content-Disposition", `attachment; filename="NovaBaseService-Info.plist"`)
		return e.Blob(200, "application/x-plist", []byte(values.String()))
	case "web", "pwa":
		e.Response.Header().Set("Content-Disposition", `attachment; filename="novabase-config.json"`)
		return e.JSON(200, map[string]any{"schema": "novabase.web.v1", "projectId": p.ID, "appId": m.ID, "serverUrl": url, "authCollection": col.Name, "platform": m.Platform, "appIdentifier": m.Identifier, "paths": paths})
	}
	return e.BadRequestError("Unsupported app platform.", nil)
}

func projectPublicKeyHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	m, err := loadMessagingApp(e.App, e.Request.PathValue("app"))
	if err != nil || m.Project == "" {
		return e.NotFoundError("Project app not found.", nil)
	}
	p, err := loadProject(e.App, m.Project)
	if err != nil {
		return e.NotFoundError("Project app not found.", nil)
	}
	return e.JSON(200, map[string]string{"publicKey": p.VAPID})
}
func projectKeyRotateHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var key string
	err := e.App.RunInTransaction(func(tx core.App) error {
		p, err := loadProject(tx, e.Request.PathValue("project"))
		if err != nil {
			return err
		}
		key, err = makeProjectVapid(tx, p.ID)
		if err != nil {
			return err
		}
		_, err = tx.DB().NewQuery(`UPDATE ` + projectTable + ` SET vapid_key={:key} WHERE id={:id}`).Bind(dbx.Params{"key": key, "id": p.ID}).Execute()
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Project not found.", nil)
	}
	if err != nil {
		return e.InternalServerError("Could not rotate the project key.", nil)
	}
	return e.JSON(200, map[string]string{"publicKey": key})
}

type projectCredential struct {
	ID       string `db:"id" json:"id"`
	Name     string `db:"name" json:"name"`
	Created  int64  `db:"created" json:"createdMs"`
	Revoked  *int64 `db:"revoked" json:"revokedMs,omitempty"`
	LastUsed *int64 `db:"last_used" json:"lastUsedMs,omitempty"`
	Hash     string `db:"hash" json:"-"`
}

func listCredentialsHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	p, err := loadProject(e.App, e.Request.PathValue("project"))
	if err != nil {
		return e.NotFoundError("Project not found.", nil)
	}
	credentials := []projectCredential{}
	if err := e.App.DB().NewQuery(`SELECT id,name,created,revoked,last_used FROM ` + credentialTable + ` WHERE project={:project} ORDER BY created DESC,id LIMIT 100`).Bind(dbx.Params{"project": p.ID}).All(&credentials); err != nil {
		return e.InternalServerError("Could not load credentials.", nil)
	}
	return e.JSON(200, map[string]any{"items": credentials})
}
func createCredentialHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	p, err := loadProject(e.App, e.Request.PathValue("project"))
	if err != nil {
		return e.NotFoundError("Project not found.", nil)
	}
	var in struct {
		Name string `json:"name"`
	}
	if e.BindBody(&in) != nil || strings.TrimSpace(in.Name) == "" || len(in.Name) > 100 {
		return e.BadRequestError("Name this server credential.", nil)
	}
	c := projectCredential{ID: newID(), Name: strings.TrimSpace(in.Name), Created: time.Now().UnixMilli()}
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return e.InternalServerError("Could not generate the credential.", nil)
	}
	token := "nbmsg_" + c.ID + "." + base64.RawURLEncoding.EncodeToString(entropy[:])
	res, err := e.App.DB().NewQuery(`INSERT INTO ` + credentialTable + `(id,project,name,created,hash) SELECT {:id},{:project},{:name},{:created},{:hash}
  WHERE (SELECT count(*) FROM ` + credentialTable + ` WHERE project={:project} AND revoked IS NULL)<20`).Bind(dbx.Params{"id": c.ID, "project": p.ID, "name": c.Name, "created": c.Created, "hash": digest(token)}).Execute()
	if err != nil {
		return e.InternalServerError("Could not save the credential.", nil)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return e.BadRequestError("Revoke a credential before creating another.", nil)
	}
	return e.JSON(201, map[string]any{"credential": c, "key": token})
}
func revokeCredentialHTTP(e *core.RequestEvent) error {
	n, err := e.App.DB().NewQuery(`UPDATE ` + credentialTable + ` SET revoked=COALESCE(revoked,{:now}) WHERE project={:project} AND id={:id}`).Bind(dbx.Params{"project": e.Request.PathValue("project"), "id": e.Request.PathValue("credential"), "now": time.Now().UnixMilli()}).Execute()
	if err != nil {
		return e.InternalServerError("Could not revoke the credential.", nil)
	}
	if count, _ := n.RowsAffected(); count == 0 {
		return e.NotFoundError("Credential not found.", nil)
	}
	return e.NoContent(204)
}

func projectSendHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	pID := e.Request.PathValue("project")
	token := e.Request.Header.Get("X-NovaBase-Messaging-Key")
	head, tail, ok := strings.Cut(token, ".")
	cID := strings.TrimPrefix(head, "nbmsg_")
	if !ok || !strings.HasPrefix(head, "nbmsg_") || !idShape.MatchString(cID) || len(tail) != 43 || len(e.Request.Header.Values("X-NovaBase-Messaging-Key")) != 1 {
		return e.UnauthorizedError("A valid project sending credential is required.", nil)
	}
	var input struct {
		AppID     string    `json:"appId"`
		Recipient string    `json:"recipient"`
		Message   SendInput `json:"message"`
	}
	idempotency := e.Request.Header.Get("Idempotency-Key")
	if e.BindBody(&input) != nil || !nativeID.MatchString(input.AppID) || len(input.Recipient) > 100 || !keyShape.MatchString(idempotency) {
		return e.BadRequestError("Pass an app ID, exact user record ID, message, and idempotency key.", nil)
	}
	var result Summary
	err := e.App.RunInTransaction(func(tx core.App) error {
		var hash string
		err := tx.DB().NewQuery(`SELECT hash FROM ` + credentialTable + ` WHERE id={:id} AND project={:project} AND revoked IS NULL`).Bind(dbx.Params{"id": cID, "project": pID}).Row(&hash)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && subtle.ConstantTimeCompare([]byte(hash), []byte(digest(token))) != 1) {
			return errCredential
		}
		if err != nil {
			return err
		}
		app, err := loadMessagingApp(tx, input.AppID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && app.Project != pID) {
			return errRecipient
		}
		if err != nil {
			return err
		}
		recipient, err := resolveRecipient(tx, app.Auth, input.Recipient)
		if err != nil {
			return err
		}
		var ids []string
		if err := tx.DB().NewQuery(`SELECT id FROM ` + installations + ` WHERE app_id={:app} AND auth={:auth} AND recipient={:recipient}`).Bind(dbx.Params{"app": app.ID, "auth": app.Auth, "recipient": recipient.id, "now": time.Now().UnixMilli()}).Column(&ids); err != nil {
			return err
		}
		selected := map[string]bool{}
		for _, id := range ids {
			selected[id] = true
		}
		result, err = enqueueDevices(tx, recipient, input.Message, idempotency, "project:"+pID+":"+app.ID, selected, 0)
		if err != nil {
			return err
		}
		_, err = tx.DB().NewQuery(`UPDATE ` + credentialTable + ` SET last_used={:now} WHERE id={:id}`).Bind(dbx.Params{"id": cID, "now": time.Now().UnixMilli()}).Execute()
		return err
	})
	switch {
	case errors.Is(err, errCredential):
		return e.UnauthorizedError("A valid project sending credential is required.", nil)
	case errors.Is(err, errRecipient):
		return e.NotFoundError("App or recipient not found in this project.", nil)
	case errors.Is(err, errSend):
		return e.BadRequestError(err.Error(), nil)
	case errors.Is(err, errConflict):
		return router.NewApiError(409, err.Error(), nil)
	case err != nil:
		return e.InternalServerError("Could not queue the notification.", nil)
	}
	code := 201
	if result.Replayed {
		code = 200
	}
	return e.JSON(code, result)
}

var errCredential = errors.New("invalid project sending credential")
