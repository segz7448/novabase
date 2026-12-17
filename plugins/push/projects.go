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
var iosStoreID = regexp.MustCompile(`^[0-9]{1,20}$`)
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
		appStore := false
		for _, c := range appColumns {
			if c.Name == "store_id" {
				appStore = true
			}
		}
		if !appStore {
			if _, err := tx.DB().NewQuery("ALTER TABLE " + messagingApps + " ADD COLUMN store_id TEXT NOT NULL DEFAULT ''").Execute(); err != nil {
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
		var projectFields []struct {
			Name string `db:"name"`
		}
		if err := tx.DB().NewQuery("PRAGMA table_info(" + projectTable + ")").All(&projectFields); err != nil {
			return err
		}
		for _, field := range []string{"project_number", "public_client_key"} {
			found := false
			for _, col := range projectFields {
				if col.Name == field {
					found = true
					break
				}
			}
			if !found {
				if _, err := tx.DB().NewQuery("ALTER TABLE " + projectTable + " ADD COLUMN " + field + " TEXT NOT NULL DEFAULT ''").Execute(); err != nil {
					return err
				}
			}
		}
		if _, err := tx.DB().NewQuery(`UPDATE ` + projectTable + ` SET project_number=CAST(100000000000+rowid AS TEXT) WHERE project_number='';
            UPDATE ` + projectTable + ` SET public_client_key='nbpub_'||lower(hex(randomblob(24))) WHERE public_client_key='';
            CREATE UNIQUE INDEX IF NOT EXISTS idx_nb_messaging_project_number ON _nb_messaging_projects(project_number) WHERE project_number!='';
            CREATE UNIQUE INDEX IF NOT EXISTS idx_nb_messaging_project_public_key ON _nb_messaging_projects(public_client_key) WHERE public_client_key!='';`).Execute(); err != nil {
			return err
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
	Number    string `db:"project_number" json:"projectNumber"`
	ClientKey string `db:"public_client_key" json:"publicClientKey"`
	ID        string `db:"id" json:"id"`
	Name      string `db:"name" json:"name"`
	Auth      string `db:"auth" json:"collection"`
	VAPID     string `db:"vapid_key" json:"vapidPublicKey"`
	Created   int64  `db:"created" json:"createdMs"`
	Apps      int    `db:"apps" json:"appCount,omitempty"`
}

const projectColumns = "id,name,auth,vapid_key,created,project_number,public_client_key"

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
		return tx.DB().NewQuery(`UPDATE `+projectTable+` SET project_number=CAST(100000000000+rowid AS TEXT),public_client_key='nbpub_'||lower(hex(randomblob(24))) WHERE id={:id} RETURNING project_number,public_client_key`).Bind(dbx.Params{"id": p.ID}).Row(&p.Number, &p.ClientKey)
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
	if err := e.App.DB().NewQuery(`SELECT id,name,auth,platform,created,project,platform_identifier,store_id FROM ` + messagingApps + ` WHERE project={:project} ORDER BY created DESC,id LIMIT 200`).Bind(dbx.Params{"project": p.ID}).All(&rows); err != nil {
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
	baseURL, err := publicBaseURL(e.App)
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	col, err := e.App.FindCachedCollectionByNameOrId(p.Auth)
	if err != nil || !col.IsAuth() || col.Name == "_superusers" {
		return e.BadRequestError("The project's auth collection no longer exists.", nil)
	}
	httpsURL, _ := url.Parse(baseURL)
	authDomain := httpsURL.Host
	storageURL := baseURL + "/api/files"
	signin := col.PasswordAuth.Enabled || col.OAuth2.Enabled || col.OTP.Enabled
	pSet := providers(e.App)
	nativeIOS := hasSlot(e.App, m.ID, "") || pSet.apns != nil && nativeAuth(e.App, user{collection: col.Id}, pSet)
	paths := map[string]string{"auth": "/api/collections/" + col.Name + "/auth-with-password", "records": "/api/collections/" + col.Name + "/records", "realtime": "/api/realtime", "storage": "/api/files", "inbox": inboxBase, "subscription": Base + "/subscriptions", "device": Base + "/devices", "receipt": Base + "/receipts", "vapidKey": Base + "/apps/" + m.ID + "/vapid-key", "topic": Base + "/topics"}
	allServices := map[string]map[string]any{
		"auth":      {"collection": col.Name, "collection_id": col.Id, "password_path": paths["auth"], "password_enabled": col.PasswordAuth.Enabled},
		"storage":   {"base_url": storageURL, "path": paths["storage"]},
		"realtime":  {"path": paths["realtime"]},
		"messaging": {"sender_id": p.Number, "inbox_path": paths["inbox"], "subscription_path": paths["subscription"], "device_path": paths["device"], "receipt_path": paths["receipt"], "vapid_key_path": paths["vapidKey"]},
	}
	switch m.Platform {
	case "android":
		e.Response.Header().Set("Content-Disposition", `attachment; filename="novabase-services.json"`)
		services := map[string]any{}
		for k, v := range paths {
			services[k] = v
		}
		for k, v := range allServices {
			services[k+"_service"] = v
		}
		services["messaging_service"] = map[string]any{"enabled": true, "sender_id": p.Number, "native_configured": pSet.fcm != nil && nativeAuth(e.App, user{collection: col.Id}, pSet)}
		services["storage_service"] = map[string]string{"storage_url": storageURL}
		return e.JSON(200, map[string]any{
			"schema": "novabase.android.v1", "configuration_version": "1",
			"project_info": map[string]any{"project_number": p.Number, "project_id": p.ID, "storage_bucket": nil, "storage_url": storageURL, "server_url": baseURL, "auth_domain": authDomain, "auth_collection": col.Name},
			"client": []map[string]any{{"client_info": map[string]any{"app_id": m.ID, "package_name": m.Identifier, "android_client_info": map[string]string{"package_name": m.Identifier}},
				"oauth_client": []any{}, "api_key": []map[string]string{{"current_key": p.ClientKey, "key_type": "public_client"}}, "services": services}},
		})
	case "ios":
		pairs := [][2]string{{"SCHEMA", "novabase.ios.v1"}, {"PLIST_VERSION", "1"}, {"PROJECT_ID", p.ID}, {"PROJECT_NUMBER", p.Number}, {"MESSAGING_SENDER_ID", p.Number}, {"PUBLIC_CLIENT_KEY", p.ClientKey}, {"APP_ID", m.ID}, {"NOVABASE_APP_ID", m.ID}, {"BUNDLE_ID", m.Identifier}, {"SERVER_URL", baseURL}, {"AUTH_DOMAIN", authDomain}, {"AUTH_COLLECTION", col.Name}, {"STORAGE_BUCKET", ""}, {"STORAGE_URL", storageURL}, {"DEVICE_PATH", paths["device"]}, {"RECEIPT_PATH", paths["receipt"]}, {"INBOX_PATH", paths["inbox"]}, {"AUTH_PATH", paths["auth"]}, {"RECORDS_PATH", paths["records"]}, {"REALTIME_PATH", paths["realtime"]}}
		if m.StoreID != "" {
			pairs = append(pairs, [2]string{"APP_STORE_ID", m.StoreID})
		}
		values := strings.Builder{}
		values.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n<plist version=\"1.0\"><dict>\n")
		for _, pair := range pairs {
			values.WriteString("<key>" + pair[0] + "</key><string>")
			_ = xml.EscapeText(&values, []byte(pair[1]))
			values.WriteString("</string>\n")
		}
		flags := []struct {
			key     string
			enabled bool
		}{{"IS_ADS_ENABLED", false}, {"IS_ANALYTICS_ENABLED", false}, {"IS_APP_INVITE_ENABLED", false}, {"IS_MESSAGING_ENABLED", true}, {"IS_NATIVE_PUSH_CONFIGURED", nativeIOS}, {"IS_SIGNIN_ENABLED", signin}}
		for _, flag := range flags {
			mark := "<false/>"
			if flag.enabled {
				mark = "<true/>"
			}
			values.WriteString("<key>" + flag.key + "</key>" + mark + "\n")
		}
		values.WriteString("</dict></plist>\n")
		e.Response.Header().Set("Content-Disposition", `attachment; filename="NovaBaseService-Info.plist"`)
		return e.Blob(200, "application/x-plist", []byte(values.String()))
	case "web", "pwa":
		e.Response.Header().Set("Content-Disposition", `attachment; filename="novabase-config.json"`)
		return e.JSON(200, map[string]any{"schema": "novabase.web.v1", "projectId": p.ID, "appId": m.ID, "serverUrl": baseURL, "authDomain": authDomain, "authCollection": col.Name, "projectNumber": p.Number, "publicClientKey": p.ClientKey, "storageBucket": nil, "storageUrl": storageURL, "messagingSenderId": p.Number, "platform": m.Platform, "appIdentifier": m.Identifier, "paths": paths, "services": allServices})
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

// Public identifiers help the apps catch an accidentally mixed config. A
// matching header alone never grants access: callers still need an app user
// token for registration or an independent server credential to send.
func correctClientKey(e *core.RequestEvent, appID string) bool {
	values := e.Request.Header.Values("X-NovaBase-Client-Key")
	if len(values) == 0 {
		return true
	} // older SDKs and legacy manifests remain compatible
	if len(values) != 1 || appID == "" {
		return false
	}
	m, err := loadMessagingApp(e.App, appID)
	if err != nil || m.Project == "" {
		return false
	}
	project, err := loadProject(e.App, m.Project)
	return err == nil && project.ClientKey != "" && values[0] == project.ClientKey
}
