package push

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
	"github.com/segz7448/novabase/tools/security"
)

func registerDeviceRoutes(e *core.ServeEvent) {
	e.Router.POST(Base+"/devices", registerNative).Bind(apis.RequireAuth(), apis.BodyLimit(8<<10))
	e.Router.GET(Base+"/devices", listNative).Bind(apis.RequireAuth())
	e.Router.DELETE(Base+"/devices/{id}", removeNative).Bind(apis.RequireAuth())
	e.Router.POST(Base+"/receipts", recordReceipt).Bind(apis.RequireAuth(), apis.BodyLimit(1024))
	e.Router.GET(Base+"/jobs/{id}", jobHTTP).Bind(apis.RequireSuperuserAuth())
	e.Router.GET(Base+"/deliveries/{id}/attempts", attemptsHTTP).Bind(apis.RequireSuperuserAuth())
	e.Router.GET(Base+"/metrics", metricsHTTP).Bind(apis.RequireSuperuserAuth())
}

func digest(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func storageKey(app core.App) string {
	if k := os.Getenv("NB_PUSH_STORAGE_KEY"); k != "" {
		return k
	}
	return os.Getenv(app.EncryptionEnv())
}

func registerNative(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	who, ok := principal(e.Auth)
	ps := providers(e.App)
	if !ok {
		return e.ForbiddenError("Native push is not enabled for this auth collection.", nil)
	}
	var in struct {
		Provider           string `json:"provider"`
		Environment        string `json:"environment"`
		AppID              string `json:"appId"`
		Token              string `json:"token"`
		InstallationSecret string `json:"installationSecret"`
	}
	if e.BindBody(&in) != nil || !proofShape.MatchString(in.InstallationSecret) {
		return e.BadRequestError("Pass a provider token and a per-installation random secret.", nil)
	}
	if in.Provider == "apns" {
		in.Token = strings.ToLower(in.Token)
	}
	if !(in.Provider == "fcm" && len(in.Token) >= 20 && len(in.Token) <= 4096 && fcmToken.MatchString(in.Token) || in.Provider == "apns" && apnsToken.MatchString(in.Token) && len(in.Token)%2 == 0) {
		return e.BadRequestError("Invalid provider or registration token.", nil)
	}
	if !validAppBinding(e.App, in.AppID, who.collection, in.Provider) || !correctClientKey(e, in.AppID) {
		return e.BadRequestError("The messaging app does not match the account or transport.", nil)
	}
	profile := ""
	if in.Provider == "apns" && in.AppID != "" && validAPNSEnv(in.Environment) && hasSlot(e.App, in.AppID, in.Environment) {
		profile = slotProfile(in.AppID, in.Environment)
	} else if nativeAuth(e.App, who, ps) {
		profile = ps.profile(in.Provider)
	}
	if in.Provider == "apns" && in.AppID != "" && hasSlot(e.App, in.AppID, "") && (!validAPNSEnv(in.Environment) || !hasSlot(e.App, in.AppID, in.Environment)) {
		return e.BadRequestError("Select a configured iOS development or production environment.", nil)
	}
	if in.Provider == "apns" && in.Environment != "" && profile != "" && !strings.HasPrefix(profile, apnsProfilePrefix) && ps.apns.base != apnsBase(in.Environment) {
		return e.BadRequestError("The host APNs transport uses a different environment.", nil)
	}
	if in.Provider == "apns" && in.Environment != "" && !validAPNSEnv(in.Environment) {
		return e.BadRequestError("Unknown APNs environment.", nil)
	}
	if !nativeAuth(e.App, who, ps) && profile == "" {
		return e.ForbiddenError("Native push is not enabled for this auth collection.", nil)
	}
	if profile == "" {
		return e.BadRequestError("This push provider is not configured.", nil)
	}
	secret := storageKey(e.App)
	if len(secret) != 32 {
		return e.InternalServerError("Configure a 32-byte push storage encryption key.", nil)
	}
	encrypted, err := security.Encrypt([]byte(in.Token), secret)
	if err != nil {
		return e.InternalServerError("Could not protect the registration token.", nil)
	}
	var d nativeDevice
	p := params(who)
	p["provider"] = in.Provider
	p["appId"] = in.AppID
	p["target"] = encrypted
	p["hash"] = digest(in.Token)
	p["profile"] = profile
	p["id"] = newID()
	p["proof"] = digest(in.InstallationSecret)
	p["now"] = time.Now().UnixMilli()

	err = e.App.RunInTransaction(func(tx core.App) error {
		// One secret identifies the installation across provider token refreshes.
		// The token hash separately prevents registering another installation's token.
		if _, err := tx.DB().NewQuery(`DELETE FROM ` + deviceTable + ` WHERE provider={:provider} AND profile={:profile} AND proof={:proof} AND token_hash!={:hash}`).Bind(p).Execute(); err != nil {
			return err
		}
		var existing, av int
		if err := tx.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM `+deviceTable+` WHERE provider={:provider} AND profile={:profile} AND token_hash={:hash} AND auth={:c} AND recipient={:r}),
   (SELECT count(*) FROM `+deviceTable+` WHERE auth={:c} AND recipient={:r})`).Bind(p).Row(&existing, &av); err != nil {
			return err
		}
		if existing == 0 && av >= maxDevices {
			return errDeviceLimit
		}
		return tx.DB().NewQuery(`INSERT INTO ` + deviceTable + `(id,auth,recipient,provider,profile,target,token_hash,proof,created,app_id)
   VALUES({:id},{:c},{:r},{:provider},{:profile},{:target},{:hash},{:proof},{:now},{:appId})
   ON CONFLICT(provider,profile,token_hash) DO UPDATE SET
    id=CASE WHEN auth!={:c} OR recipient!={:r} OR ({:appId}!='' AND app_id!={:appId}) THEN {:id} ELSE id END,app_id=CASE WHEN auth!={:c} OR recipient!={:r} THEN {:appId} ELSE COALESCE(NULLIF({:appId},''),app_id) END,auth={:c},recipient={:r},target={:target}
   WHERE proof={:proof} RETURNING id,provider,created`).Bind(p).One(&d)
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return router.NewApiError(http.StatusConflict, "This token is already tied to a different installation.", nil)
	case errors.Is(err, errDeviceLimit):
		return router.NewApiError(http.StatusConflict, errDeviceLimit.Error(), nil)
	case err != nil:
		return e.InternalServerError("Could not register device.", nil)
	}
	return e.JSON(http.StatusOK, d)
}

var errDeviceLimit = errors.New("Device registration limit reached")

func listNative(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	who, ok := principal(e.Auth)
	if !ok {
		return e.ForbiddenError("Only app users can list their devices.", nil)
	}
	items := []nativeDevice{}
	if err := e.App.DB().NewQuery(`SELECT id,provider,created,app_id FROM ` + deviceTable + ` WHERE auth={:c} AND recipient={:r} ORDER BY created`).Bind(params(who)).All(&items); err != nil {
		return e.InternalServerError("Could not list devices.", nil)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func removeNative(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	who, ok := principal(e.Auth)
	id := e.Request.PathValue("id")
	if !ok || !idShape.MatchString(id) {
		return e.NotFoundError("Device not found.", nil)
	}
	p := params(who)
	p["id"] = id
	result, err := e.App.DB().NewQuery(`DELETE FROM ` + deviceTable + ` WHERE auth={:c} AND recipient={:r} AND id={:id}`).Bind(p).Execute()
	if err != nil {
		return e.InternalServerError("Could not remove device.", nil)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return e.NotFoundError("Device not found.", nil)
	}
	return e.NoContent(http.StatusNoContent)
}

func allowedDistributor(endpoint string) bool {
	if !validEndpoint(endpoint) {
		return false
	}
	u, _ := url.Parse(endpoint)
	origin := "https://" + strings.ToLower(u.Hostname())
	for _, allowed := range strings.Split(os.Getenv("NB_PUSH_UNIFIED_ORIGINS"), ",") {
		if origin == strings.ToLower(strings.TrimSpace(allowed)) {
			return true
		}
	}
	return false
}

func recordReceipt(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	who, ok := principal(e.Auth)
	if !ok {
		return e.ForbiddenError("Only app users can record a receipt.", nil)
	}
	var in struct {
		ID     string `json:"deliveryId"`
		Device string `json:"deviceId"`
		Event  string `json:"event"`
	}
	if e.BindBody(&in) != nil || !idShape.MatchString(in.ID) || !idShape.MatchString(in.Device) || (in.Event != "received" && in.Event != "opened") {
		return e.BadRequestError("Invalid receipt.", nil)
	}
	p := params(who)
	p["id"] = in.ID
	p["dev"] = in.Device
	p["now"] = time.Now().UnixMilli()
	column := "received"
	if in.Event == "opened" {
		column = "opened"
	}
	// Device callbacks can come before the provider response. An attempt must
	// exist, but a receipt is independent of the recorded provider outcome.
	result, err := e.App.DB().NewQuery(`UPDATE ` + delTable + ` SET ` + column + `=COALESCE(` + column + `,{:now})
  WHERE id={:id} AND subscription={:dev} AND auth={:c} AND recipient={:r} AND attempts>0 AND
  ((provider IN ('web','unifiedpush') AND EXISTS(SELECT 1 FROM ` + subsTable + ` WHERE id={:dev} AND auth={:c} AND recipient={:r})) OR
   (provider IN ('fcm','apns') AND EXISTS(SELECT 1 FROM ` + deviceTable + ` WHERE id={:dev} AND auth={:c} AND recipient={:r})))`).Bind(p).Execute()
	if err != nil {
		return e.InternalServerError("Could not save receipt.", nil)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return e.NotFoundError("Delivery not found.", nil)
	}
	return e.NoContent(http.StatusNoContent)
}

func jobHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	id := e.Request.PathValue("id")
	if !idShape.MatchString(id) {
		return e.NotFoundError("Job not found.", nil)
	}
	var n int
	if err := e.App.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM ` + jobTable + ` WHERE id={:job})`).Bind(dbx.Params{"job": id}).Row(&n); err != nil {
		return e.InternalServerError("Could not load job.", nil)
	}
	if n == 0 {
		return e.NotFoundError("Job not found.", nil)
	}
	out := Summary{ID: id}
	if err := summarize(e.App, &out); err != nil {
		return e.InternalServerError("Could not load job.", nil)
	}
	return e.JSON(http.StatusOK, out)
}

func attemptsHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	id := e.Request.PathValue("id")
	if !idShape.MatchString(id) {
		return e.NotFoundError("Delivery not found.", nil)
	}
	type attempt struct {
		Generation int    `db:"generation" json:"attempt"`
		Started    int64  `db:"started" json:"startedMs"`
		Finished   *int64 `db:"finished" json:"finishedMs"`
		Status     string `db:"status" json:"status"`
		Code       *int   `db:"http_status" json:"httpStatus"`
		Error      string `db:"error" json:"error,omitempty"`
	}
	items := []attempt{}
	if err := e.App.DB().NewQuery(`SELECT generation,started,finished,status,http_status,error FROM ` + attemptTable + ` WHERE delivery={:id} ORDER BY generation`).Bind(dbx.Params{"id": id}).All(&items); err != nil {
		return e.InternalServerError("Could not list attempts.", nil)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func metricsHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	type point struct {
		Provider string `db:"provider" json:"provider"`
		Status   string `db:"status" json:"status"`
		Count    int    `db:"count" json:"count"`
		Attempts int    `db:"attempts" json:"attempts"`
		Received int    `db:"received" json:"observedReceived"`
		Opened   int    `db:"opened" json:"observedOpened"`
		Oldest   int64  `db:"oldest" json:"oldestMs"`
	}
	projectID := e.Request.URL.Query().Get("project")
	p := dbx.Params{"since": time.Now().Add(-24 * time.Hour).UnixMilli(), "project": projectID, "jobprefix": "project:" + projectID + ":"}
	filter := ` AND ({:project}='' OR EXISTS(SELECT 1 FROM ` + jobTable + ` j WHERE j.id=d.job AND (
        substr(j.source,1,length({:jobprefix}))={:jobprefix} OR EXISTS(SELECT 1 FROM ` + campaignTable + ` c WHERE j.source='campaign:'||c.id AND c.project={:project})
     )) OR EXISTS(SELECT 1 FROM _nb_push_subscriptions ws JOIN ` + messagingApps + ` a ON a.id=ws.app_id WHERE a.project={:project} AND ws.id=d.subscription)
       OR EXISTS(SELECT 1 FROM _nb_push_devices nd JOIN ` + messagingApps + ` a ON a.id=nd.app_id WHERE a.project={:project} AND nd.id=d.subscription))`
	items := []point{}
	if err := e.App.DB().NewQuery(`SELECT provider,status,count(*) AS count,sum(attempts) AS attempts,count(received) AS received,count(opened) AS opened,min(created) AS oldest
  FROM ` + delTable + ` d WHERE created>={:since}` + filter + ` GROUP BY provider,status`).Bind(p).All(&items); err != nil {
		return e.InternalServerError("Could not load push metrics.", nil)
	}
	type latency struct {
		Provider string `db:"provider" json:"provider"`
		P50      int64  `db:"p50" json:"p50Ms"`
		P95      int64  `db:"p95" json:"p95Ms"`
		P99      int64  `db:"p99" json:"p99Ms"`
	}
	values := []latency{}
	if err := e.App.DB().NewQuery(`WITH delays AS (
      SELECT provider,max(0,completed-created) AS ms,
        row_number() OVER (PARTITION BY provider ORDER BY max(0,completed-created)) AS at,
        count(*) OVER(PARTITION BY provider) AS n
      FROM ` + delTable + ` d WHERE created>={:since} AND status='accepted' AND completed IS NOT NULL` + filter + `
    ) SELECT provider,max(CASE WHEN at=(n*50+99)/100 THEN ms END) AS p50,
      max(CASE WHEN at=(n*95+99)/100 THEN ms END) AS p95,max(CASE WHEN at=(n*99+99)/100 THEN ms END) AS p99
      FROM delays GROUP BY provider`).Bind(p).All(&values); err != nil {
		return e.InternalServerError("Could not load push latencies.", nil)
	}
	ps := providers(e.App)
	projectAPNS := 0
	if projectID != "" && len(storageKey(e.App)) == 32 {
		if err := e.App.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM ` + apnsSlotTable + ` s JOIN ` + messagingApps + ` a ON a.id=s.app_id WHERE a.project={:project})`).Bind(p).Row(&projectAPNS); err != nil {
			return e.InternalServerError("Could not load project transport status.", nil)
		}
	}
	return e.JSON(http.StatusOK, map[string]any{"windowSeconds": 86400, "receiptCoverage": "opt-in app reports; missing is unknown", "items": items, "providerAcceptanceLatency": values, "dispatchPaused": dispatchPaused(e.App), "transports": map[string]bool{"web": true, "fcm": ps.fcm != nil, "apns": ps.apns != nil || projectAPNS > 0, "unifiedpush": strings.TrimSpace(os.Getenv("NB_PUSH_UNIFIED_ORIGINS")) != ""}})
}
