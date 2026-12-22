package push

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
)

const campaignTable = "_nb_push_campaigns"
const topicTable = "_nb_push_topics"
const messagingApps = "_nb_push_apps"
const audienceCap = 500

var errAudienceChanged = errors.New("campaign audience changed")
var errAudience = errors.New("invalid target or audience exceeds 500 installations")

type campaignInput struct {
	Name        string    `json:"name"`
	Target      string    `json:"target"`
	Collection  string    `json:"collection"`
	Value       string    `json:"value"`
	AppID       string    `json:"appId,omitempty"`
	ProjectID   string    `json:"projectId,omitempty"`
	AudienceKey string    `json:"audienceKey,omitempty"`
	ApprovedIDs []string  `json:"approvedIds,omitempty"`
	Platforms   []string  `json:"platforms"`
	Schedule    int64     `json:"scheduleMs"`
	Message     SendInput `json:"message"`
}
type campaign struct {
	ProjectID string `db:"project" json:"projectId,omitempty"`
	ID        string `db:"id" json:"id"`
	Name      string `db:"name" json:"name"`
	Status    string `db:"status" json:"status"`
	Schedule  int64  `db:"schedule" json:"scheduleMs"`
	Created   int64  `db:"created" json:"createdMs"`
	Devices   int    `db:"devices" json:"devices"`
	Users     int    `db:"users" json:"users"`
	Error     string `db:"error" json:"error,omitempty"`
	Content   string `db:"content" json:"-"`
}

const campaignColumns = "id,name,status,schedule,created,devices,users,error,content,project"

func initCampaigns(app core.App) error {
	_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_push_campaigns (
  id TEXT PRIMARY KEY,name TEXT NOT NULL,status TEXT NOT NULL,schedule INTEGER NOT NULL,created INTEGER NOT NULL,
  devices INTEGER NOT NULL,users INTEGER NOT NULL,error TEXT NOT NULL DEFAULT '',content TEXT NOT NULL,
  actor TEXT NOT NULL,idempotency TEXT,payload_hash TEXT NOT NULL,UNIQUE(actor,idempotency));
 CREATE INDEX IF NOT EXISTS idx_nb_push_campaign_due ON _nb_push_campaigns(status,schedule);
 CREATE TABLE IF NOT EXISTS _nb_push_topics (device TEXT NOT NULL,auth TEXT NOT NULL,recipient TEXT NOT NULL,topic TEXT NOT NULL,PRIMARY KEY(device,topic));
 CREATE INDEX IF NOT EXISTS idx_nb_push_topic_owner ON _nb_push_topics(auth,topic,recipient);
 CREATE TABLE IF NOT EXISTS _nb_push_apps (id TEXT PRIMARY KEY,name TEXT NOT NULL,auth TEXT NOT NULL,platform TEXT NOT NULL,created INTEGER NOT NULL);`).Execute()
	return err
}
func registerCampaignRoutes(e *core.ServeEvent) {
	r := e.Router
	r.POST(Base+"/campaigns", createCampaignHTTP).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(24<<10))
	r.POST(Base+"/campaigns/preview", previewCampaignHTTP).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(24<<10))
	r.GET(Base+"/campaigns", listCampaignsHTTP).Bind(apis.RequireSuperuserAuth())
	r.GET(Base+"/campaigns/{id}", campaignDetailHTTP).Bind(apis.RequireSuperuserAuth())
	r.POST(Base+"/campaigns/{id}/cancel", cancelCampaignHTTP).Bind(apis.RequireSuperuserAuth())
	r.GET(Base+"/installations", installationRegistryHTTP).Bind(apis.RequireSuperuserAuth())
	r.DELETE(Base+"/installations/{id}", removeInstallationHTTP).Bind(apis.RequireSuperuserAuth())
	r.POST(Base+"/topics", topicHTTP(true)).Bind(apis.RequireAuth(), apis.BodyLimit(1024))
	r.DELETE(Base+"/topics", topicHTTP(false)).Bind(apis.RequireAuth(), apis.BodyLimit(1024))
	r.POST(Base+"/apps", createMessagingAppHTTP).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
	r.GET(Base+"/apps", listMessagingAppsHTTP).Bind(apis.RequireSuperuserAuth())
	r.GET(Base+"/client-config", clientConfigHTTP).Bind(apis.RequireSuperuserAuth())
}

func validCampaign(in *campaignInput, now int64) error {
	in.ApprovedIDs = nil // never trust a client-provided target snapshot
	in.Name = strings.TrimSpace(in.Name)
	in.Message.Title = strings.TrimSpace(in.Message.Title)
	if in.Name == "" || len(in.Name) > 100 || in.Collection == "" || len(in.Collection) > 100 || len(in.Value) > 1000 {
		return errAudience
	}
	switch in.Target {
	case "user", "device", "topic", "segment":
	default:
		return errAudience
	}
	if in.Value == "" || len(in.Platforms) == 0 || len(in.Platforms) > 3 {
		return errAudience
	}
	seen := map[string]bool{}
	for _, p := range in.Platforms {
		if seen[p] || !(p == "web" || p == "android" || p == "ios") {
			return errAudience
		}
		seen[p] = true
	}
	if in.Schedule < 0 || in.Schedule > now+int64((90*24*time.Hour)/time.Millisecond) {
		return errAudience
	}
	m := in.Message
	if m.Title == "" || len(m.Title) > 180 || len(m.Body) > 8000 || len(m.Tag) > 64 || !validLink(m.URL) || !validLink(m.Image) || !validLink(m.Icon) || !validLink(m.Badge) || !validTransportHints(m) || (m.Urgency != "" && !urgencies[m.Urgency]) || (m.Topic != "" && !topicShape.MatchString(m.Topic)) || (m.TTL != nil && (*m.TTL < 0 || *m.TTL > 2419200)) {
		return errSend
	}
	if m.Image != "" && !strings.HasPrefix(m.Image, "https://") {
		return errSend
	}
	_, err := payloadFor(m)
	return err
}

type installation struct {
	ID        string `db:"id" json:"id"`
	Auth      string `db:"auth" json:"collection"`
	Recipient string `db:"recipient" json:"recipient"`
	Provider  string `db:"provider" json:"provider"`
	Created   int64  `db:"created" json:"createdMs"`
	Agent     string `db:"agent" json:"agent,omitempty"`
	Profile   string `db:"profile" json:"-"`
	AppID     string `db:"app_id" json:"appId,omitempty"`
	Endpoint  string `db:"endpoint" json:"-"`
}

const installations = `(SELECT id,auth,recipient,provider,created,agent,'' AS profile,endpoint,app_id FROM _nb_push_subscriptions WHERE expiration IS NULL OR expiration>{:now}
 UNION ALL SELECT id,auth,recipient,provider,created,'' AS agent,profile,'' AS endpoint,app_id FROM _nb_push_devices)`

type audience struct {
	Users       int            `json:"users"`
	Devices     int            `json:"devices"`
	AudienceKey string         `json:"audienceKey"`
	Platforms   map[string]int `json:"platforms"`
	byUser      map[user]map[string]bool
}

func getAudience(app core.App, in campaignInput) (audience, error) {
	a := audience{Platforms: map[string]int{}, byUser: map[user]map[string]bool{}}
	col, err := app.FindCachedCollectionByNameOrId(in.Collection)
	if err != nil || !col.IsAuth() || col.Name == "_superusers" {
		return a, errAudience
	}
	params := dbx.Params{"collection": col.Id, "target": in.Value, "now": time.Now().UnixMilli(), "limit": audienceCap + 1}
	selectProviders := []string{}
	for _, platform := range in.Platforms {
		switch platform {
		case "web":
			selectProviders = append(selectProviders, "'web'")
		case "android":
			selectProviders = append(selectProviders, "'fcm'", "'unifiedpush'")
		case "ios":
			selectProviders = append(selectProviders, "'apns'")
		}
	}
	var where string
	switch in.Target {
	case "user":
		where = " AND d.recipient={:target}"
	case "device":
		if !idShape.MatchString(in.Value) {
			return a, errAudience
		}
		where = " AND d.id={:target}"
	case "topic":
		if !keyShape.MatchString(in.Value) {
			return a, errAudience
		}
		where = ` AND EXISTS(SELECT 1 FROM ` + topicTable + ` t WHERE t.device=d.id AND t.auth=d.auth AND t.recipient=d.recipient AND t.topic={:target})`
	case "segment":
		records, err := app.FindRecordsByFilter(col.Id, in.Value, "id", audienceCap+1, 0)
		if err != nil || len(records) > audienceCap {
			return a, errAudience
		}
		if len(records) == 0 {
			return a, nil
		}
		ids := make([]string, 0, len(records))
		for _, rec := range records {
			ids = append(ids, rec.Id)
		}
		encoded, _ := json.Marshal(ids)
		params["ids"] = string(encoded)
		where = ` AND d.recipient IN (SELECT value FROM json_each({:ids}))`
	}
	if in.AppID != "" {
		if !nativeID.MatchString(in.AppID) {
			return a, errAudience
		}
		params["appId"] = in.AppID
		where += " AND d.app_id={:appId}"
	}
	if in.ProjectID != "" {
		project, err := loadProject(app, in.ProjectID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && project.Auth != col.Id) {
			return a, errAudience
		}
		if err != nil {
			return a, err
		}
		params["project"] = project.ID
		where += ` AND EXISTS(SELECT 1 FROM ` + messagingApps + ` a WHERE a.id=d.app_id AND a.project={:project})`
	}
	var rows []installation
	ps := providers(app)
	for k, v := range map[string]string{"fcm": ps.profile("fcm"), "apns": ps.profile("apns")} {
		params[k] = v
	}
	// Transport slots unavailable for this collection are never previewed as reachable.
	if !nativeAuth(app, user{collection: col.Id}, ps) {
		params["fcm"] = ""
		params["apns"] = ""
	}
	sqlQuery := `SELECT d.* FROM ` + installations + ` d WHERE d.auth={:collection} AND d.provider IN (` + strings.Join(selectProviders, ",") + `)` + where + `
  AND (d.provider NOT IN ('fcm','apns') OR (d.provider='fcm' AND profile={:fcm} AND {:fcm}!='') OR (d.provider='apns' AND ((profile={:apns} AND {:apns}!='') OR EXISTS(SELECT 1 FROM ` + apnsSlotTable + ` a WHERE a.app_id=d.app_id AND d.profile='project-apns:'||d.app_id||':'||a.environment))))
  ORDER BY d.id LIMIT {:limit}`
	if err := app.DB().NewQuery(sqlQuery).Bind(params).All(&rows); err != nil {
		return a, err
	}
	if len(rows) > audienceCap {
		return a, errAudience
	}
	for _, row := range rows {
		if row.Provider == "unifiedpush" && !allowedDistributor(row.Endpoint) {
			continue
		}
		who := user{row.Auth, row.Recipient}
		if a.byUser[who] == nil {
			if _, err := app.FindRecordById(col, who.id); errors.Is(err, sql.ErrNoRows) {
				continue
			} else if err != nil {
				return a, err
			}
			a.byUser[who] = map[string]bool{}
		}
		a.byUser[who][row.ID] = true
		a.Devices++
		platform := "web"
		if row.Provider == "fcm" || row.Provider == "unifiedpush" {
			platform = "android"
		} else if row.Provider == "apns" {
			platform = "ios"
		}
		a.Platforms[platform]++
	}
	a.Users = len(a.byUser)
	a.AudienceKey = digest(strings.Join(a.deviceIDs(), ","))
	return a, nil
}

func (a audience) deviceIDs() []string {
	ids := make([]string, 0, a.Devices)
	for _, installations := range a.byUser {
		for id := range installations {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func previewCampaignHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var in campaignInput
	if e.BindBody(&in) != nil || validCampaign(&in, time.Now().UnixMilli()) != nil {
		return e.BadRequestError("Check the content, target, platform, and schedule.", nil)
	}
	out, err := getAudience(e.App, in)
	if errors.Is(err, errAudience) {
		return e.BadRequestError(err.Error(), nil)
	} else if err != nil {
		return e.InternalServerError("Audience preview unavailable.", nil)
	}
	return e.JSON(200, out)
}

func createCampaignHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var in campaignInput
	now := time.Now().UnixMilli()
	key := e.Request.Header.Get("Idempotency-Key")
	if e.BindBody(&in) != nil || validCampaign(&in, now) != nil || !keyShape.MatchString(key) || len(e.Request.Header.Values("Idempotency-Key")) != 1 {
		return e.BadRequestError("Provide valid campaign content, audience, platforms, schedule, and an idempotency key.", nil)
	}
	raw, _ := json.Marshal(in)
	hash := sha256.Sum256(raw)
	digest := hex.EncodeToString(hash[:])
	actor := e.Auth.Id
	var out campaign
	replayed := false
	err := e.App.RunInTransaction(func(tx core.App) error {
		p := dbx.Params{"actor": actor, "key": key}
		var old string
		var id string
		err := tx.DB().NewQuery(`SELECT id,payload_hash FROM `+campaignTable+` WHERE actor={:actor} AND idempotency={:key}`).Bind(p).Row(&id, &old)
		if err == nil {
			if old != digest {
				return errConflict
			}
			replayed = true
			return tx.DB().NewQuery(`SELECT ` + campaignColumns + ` FROM ` + campaignTable + ` WHERE id={:id}`).Bind(dbx.Params{"id": id}).One(&out)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if in.Schedule != 0 && in.Schedule < now-30000 {
			return errAudience
		}
		match, err := getAudience(tx, in)
		if err != nil {
			return err
		}
		if match.Devices == 0 {
			return errAudience
		}
		if in.AudienceKey == "" || in.AudienceKey != match.AudienceKey {
			return errAudienceChanged
		}
		in.ApprovedIDs = match.deviceIDs()
		snapshot, _ := json.Marshal(in)
		schedule := max(now, in.Schedule)
		out = campaign{ID: newID(), ProjectID: in.ProjectID, Name: in.Name, Status: "scheduled", Schedule: schedule, Created: now, Devices: match.Devices, Users: match.Users}
		p["id"] = out.ID
		p["name"] = out.Name
		p["schedule"] = schedule
		p["now"] = now
		p["users"] = out.Users
		p["devices"] = out.Devices
		p["content"] = string(snapshot)
		p["hash"] = digest
		p["project"] = in.ProjectID
		_, err = tx.DB().NewQuery(`INSERT INTO ` + campaignTable + `(id,name,status,schedule,created,devices,users,content,actor,idempotency,payload_hash,project)
  VALUES({:id},{:name},'scheduled',{:schedule},{:now},{:devices},{:users},{:content},{:actor},{:key},{:hash},{:project})`).Bind(p).Execute()
		return err
	})
	if errors.Is(err, errAudienceChanged) {
		return router.NewApiError(409, "Audience changed. Preview again before queueing.", nil)
	}
	if errors.Is(err, errConflict) {
		return router.NewApiError(409, err.Error(), nil)
	}
	if errors.Is(err, errAudience) {
		return e.BadRequestError("No eligible installations, invalid audience, or audience limit exceeded.", nil)
	}
	if err != nil {
		return e.InternalServerError("Could not save campaign.", nil)
	}
	pushWakeOnCommit(e.App)
	status := 201
	if replayed {
		status = 200
	}
	return e.JSON(status, out)
}

func workCampaign(app core.App) (bool, error) {
	lock := dispatchLock(app)
	lock.RLock()
	defer lock.RUnlock()
	if dispatchPaused(app) {
		return false, nil
	}
	now := time.Now().UnixMilli()
	p := dbx.Params{"now": now}
	var due int
	if err := app.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM ` + campaignTable + ` WHERE status='scheduled' AND schedule<={:now})`).Bind(p).Row(&due); err != nil || due == 0 {
		return false, err
	}
	found := false
	err := app.RunInTransaction(func(tx core.App) error {
		var c campaign
		if err := tx.DB().NewQuery(`SELECT ` + campaignColumns + ` FROM ` + campaignTable + ` WHERE status='scheduled' AND schedule<={:now} ORDER BY schedule,id LIMIT 1`).Bind(p).One(&c); errors.Is(err, sql.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		found = true
		p := dbx.Params{"id": c.ID, "status": "queued", "error": "", "devices": 0, "users": 0}
		var in campaignInput
		if json.Unmarshal([]byte(c.Content), &in) != nil {
			p["status"] = "failed"
			p["error"] = "Stored campaign is invalid."
		} else {
			ttl := defaultTTL
			if in.Message.TTL != nil {
				ttl = *in.Message.TTL
			}
			window := int64(ttl) * 1000
			if ttl == 0 {
				window = 5000
			}
			if now >= c.Schedule+window {
				p["status"] = "expired"
				p["error"] = "The campaign missed its dispatch window."
			} else {
				a, err := getAudience(tx, in)
				if errors.Is(err, errAudience) {
					p["status"] = "failed"
					p["error"] = "Target invalid or audience exceeds the limit."
				} else if err != nil {
					return err
				} else {
					approved := map[string]bool{}
					for _, id := range in.ApprovedIDs {
						approved[id] = true
					}
					a.Devices = 0
					for who, selected := range a.byUser {
						for id := range selected {
							if !approved[id] {
								delete(selected, id)
							}
						}
						if len(selected) == 0 {
							delete(a.byUser, who)
						} else {
							a.Devices += len(selected)
						}
					}
					a.Users = len(a.byUser)
					p["devices"] = a.Devices
					p["users"] = a.Users
					if a.Devices == 0 {
						p["status"] = "empty"
						p["error"] = "No eligible installations at dispatch."
					}
					for who, selected := range a.byUser {
						summary, err := enqueueDevices(tx, who, in.Message, c.ID, "campaign:"+c.ID, selected, c.Schedule)
						if err != nil {
							return err
						}
						if in.Target == "topic" {
							if _, err := tx.DB().NewQuery(`UPDATE ` + jobTable + ` SET required_topic={:topic} WHERE id={:id}`).Bind(dbx.Params{"id": summary.ID, "topic": in.Value}).Execute(); err != nil {
								return err
							}
						}
					}
				}
			}
		}
		_, err := tx.DB().NewQuery(`UPDATE ` + campaignTable + ` SET status={:status},error={:error},devices={:devices},users={:users},content='' WHERE id={:id}`).Bind(p).Execute()
		return err
	})
	return found, err
}

func listCampaignsHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	rows := []campaign{}
	limit := 40
	if l := e.Request.URL.Query().Get("limit"); l != "" {
		v, err := strconv.Atoi(l)
		if err != nil || v < 1 || v > 100 {
			return e.BadRequestError("Limit must be 1–100.", nil)
		}
		limit = v
	}
	if err := e.App.DB().NewQuery(`SELECT ` + campaignColumns + ` FROM ` + campaignTable + ` WHERE ({:project}='' OR project={:project}) ORDER BY created DESC,id LIMIT {:limit}`).Bind(dbx.Params{"limit": limit, "project": e.Request.URL.Query().Get("project")}).All(&rows); err != nil {
		return e.InternalServerError("Campaigns unavailable.", nil)
	}
	return e.JSON(200, map[string]any{"items": rows})
}
func campaignDetailHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var c campaign
	id := e.Request.PathValue("id")
	p := dbx.Params{"id": id, "source": "campaign:" + id, "project": e.Request.URL.Query().Get("project")}
	if err := e.App.DB().NewQuery(`SELECT ` + campaignColumns + ` FROM ` + campaignTable + ` WHERE id={:id} AND ({:project}='' OR project={:project})`).Bind(p).One(&c); errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Campaign not found.", nil)
	} else if err != nil {
		return e.InternalServerError("Campaign unavailable.", nil)
	}
	rows := []Delivery{}
	if err := e.App.DB().NewQuery(`SELECT ` + delColumns + ` FROM ` + delTable + ` WHERE job IN (SELECT id FROM ` + jobTable + ` WHERE source={:source}) ORDER BY seq`).Bind(p).All(&rows); err != nil {
		return e.InternalServerError("Campaign results unavailable.", nil)
	}
	return e.JSON(200, map[string]any{"campaign": c, "deliveries": rows})
}
func cancelCampaignHTTP(e *core.RequestEvent) error {
	n, err := e.App.DB().NewQuery(`UPDATE ` + campaignTable + ` SET status='canceled',content='' WHERE id={:id} AND status='scheduled' AND ({:project}='' OR project={:project})`).Bind(dbx.Params{"id": e.Request.PathValue("id"), "project": e.Request.URL.Query().Get("project")}).Execute()
	if err != nil {
		return e.InternalServerError("Could not cancel campaign.", nil)
	}
	if count, _ := n.RowsAffected(); count == 0 {
		return router.NewApiError(409, "Only an existing scheduled campaign can be canceled.", nil)
	}
	return e.NoContent(204)
}

func topicHTTP(add bool) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		who, ok := principal(e.Auth)
		if !ok {
			return e.ForbiddenError("Only app users can change subscriptions.", nil)
		}
		var in struct {
			Device string `json:"deviceId"`
			Topic  string `json:"topic"`
		}
		if e.BindBody(&in) != nil || !idShape.MatchString(in.Device) || !keyShape.MatchString(in.Topic) {
			return e.BadRequestError("Pass a device ID and topic.", nil)
		}
		p := params(who)
		p["dev"] = in.Device
		p["topic"] = in.Topic
		p["now"] = time.Now().UnixMilli()
		if add {
			n, err := e.App.DB().NewQuery(`INSERT OR IGNORE INTO ` + topicTable + `(device,auth,recipient,topic) SELECT {:dev},{:c},{:r},{:topic}
   WHERE EXISTS(SELECT 1 FROM ` + installations + ` d WHERE id={:dev} AND auth={:c} AND recipient={:r})
   AND (SELECT count(*) FROM ` + topicTable + ` WHERE device={:dev})<100`).Bind(p).Execute()
			if err != nil {
				return e.InternalServerError("Could not join topic.", nil)
			}
			if count, _ := n.RowsAffected(); count == 0 {
				var existing int
				if err := e.App.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM ` + topicTable + ` WHERE device={:dev} AND auth={:c} AND recipient={:r} AND topic={:topic})`).Bind(p).Row(&existing); err != nil || existing == 0 {
					return e.BadRequestError("Unknown installation or topic limit reached.", nil)
				}
			}
		} else if _, err := e.App.DB().NewQuery(`DELETE FROM ` + topicTable + ` WHERE device={:dev} AND auth={:c} AND recipient={:r} AND topic={:topic}`).Bind(p).Execute(); err != nil {
			return e.InternalServerError("Could not leave topic.", nil)
		}
		return e.NoContent(204)
	}
}

func installationRegistryHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	q := e.Request.URL.Query()
	p := dbx.Params{"now": time.Now().UnixMilli(), "collection": q.Get("collection"), "recipient": q.Get("recipient"), "provider": q.Get("provider"), "cursor": q.Get("cursor"), "project": q.Get("project")}
	rows := []installation{}
	if err := e.App.DB().NewQuery(`SELECT * FROM ` + installations + ` WHERE ({:collection}='' OR auth={:collection}) AND ({:recipient}='' OR recipient={:recipient}) AND ({:provider}='' OR provider={:provider}) AND ({:project}='' OR app_id IN (SELECT id FROM ` + messagingApps + ` WHERE project={:project})) AND id>{:cursor} ORDER BY id LIMIT 101`).Bind(p).All(&rows); err != nil {
		return e.InternalServerError("Installations unavailable.", nil)
	}
	cursor := ""
	if len(rows) > 100 {
		rows = rows[:100]
		cursor = rows[99].ID
	}
	return e.JSON(200, map[string]any{"items": rows, "nextCursor": cursor})
}
func removeInstallationHTTP(e *core.RequestEvent) error {
	id := e.Request.PathValue("id")
	if !idShape.MatchString(id) {
		return e.NotFoundError("Installation not found.", nil)
	}
	n := int64(0)
	err := e.App.RunInTransaction(func(tx core.App) error {
		for _, table := range []string{subsTable, deviceTable} {
			res, err := tx.DB().NewQuery(`DELETE FROM ` + table + ` WHERE id={:id}`).Bind(dbx.Params{"id": id}).Execute()
			if err != nil {
				return err
			}
			rows, _ := res.RowsAffected()
			n += rows
		}
		return nil
	})
	if err != nil {
		return e.InternalServerError("Could not remove installation.", nil)
	}
	if n == 0 {
		return e.NotFoundError("Installation not found.", nil)
	}
	return e.NoContent(204)
}

func clientConfigHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	q := e.Request.URL.Query()
	platform, appID := q.Get("platform"), q.Get("appId")
	if !(platform == "web" || platform == "pwa" || platform == "android" || platform == "ios") || !nativeID.MatchString(appID) {
		return e.BadRequestError("Pass one supported platform and an app identifier.", nil)
	}
	u, err := url.Parse(e.App.Settings().Meta.AppURL)
	if err != nil || u.User != nil || u.Hostname() == "" || u.Fragment != "" || u.RawQuery != "" || !(u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")) {
		return e.BadRequestError("Set the public HTTPS App URL in NovaBase settings first.", nil)
	}
	project, err := loadMessagingApp(e.App, appID)
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Messaging app not found.", nil)
	}
	if err != nil {
		return e.InternalServerError("Messaging app unavailable.", nil)
	}
	if project.Platform != platform {
		return e.BadRequestError("Choose the platform configured for this app.", nil)
	}
	col, err := e.App.FindCachedCollectionByNameOrId(project.Auth)
	if err != nil || !col.IsAuth() || col.Name == "_superusers" {
		return e.BadRequestError("Choose an app auth collection.", nil)
	}
	cfg, err := loadConfig(e.App)
	if err != nil {
		return e.InternalServerError("Public push key unavailable.", nil)
	}
	ps := providers(e.App)
	native := nativeAuth(e.App, user{collection: col.Id}, ps)
	projectID, publicKey := project.ID, cfg.pubB64
	if project.Project != "" {
		p, err := loadProject(e.App, project.Project)
		if err != nil {
			return e.NotFoundError("Project not found.", nil)
		}
		projectID, publicKey = p.ID, p.VAPID
	}
	out := map[string]any{"schema": "novabase.messaging.v1", "projectId": projectID, "appId": appID, "platform": platform, "serverUrl": strings.TrimRight(u.String(), "/"), "authCollection": col.Name, "authCollectionId": col.Id, "vapidPublicKey": publicKey, "paths": map[string]string{"inbox": inboxBase, "subscription": Base + "/subscriptions", "device": Base + "/devices", "receipt": Base + "/receipts", "topic": Base + "/topics"}, "transports": map[string]bool{"web": true, "android": native && ps.fcm != nil, "ios": native && ps.apns != nil, "unifiedpush": strings.TrimSpace(os.Getenv("NB_PUSH_UNIFIED_ORIGINS")) != ""}}
	e.Response.Header().Set("Content-Disposition", `attachment; filename="novabase-messaging-`+platform+`.json"`)
	return e.JSON(200, out)
}

const inboxBase = "/api/novabase/inbox"

type messagingApp struct {
	StoreID    string `db:"store_id" json:"storeId,omitempty"`
	Identifier string `db:"platform_identifier" json:"identifier,omitempty"`
	Project    string `db:"project" json:"projectId,omitempty"`
	ID         string `db:"id" json:"id"`
	Name       string `db:"name" json:"name"`
	Auth       string `db:"auth" json:"collection"`
	Platform   string `db:"platform" json:"platform"`
	Created    int64  `db:"created" json:"createdMs"`
}

func loadMessagingApp(app core.App, id string) (messagingApp, error) {
	var out messagingApp
	err := app.DB().NewQuery(`SELECT id,name,auth,platform,created,project,platform_identifier,store_id FROM ` + messagingApps + ` WHERE id={:id}`).Bind(dbx.Params{"id": id}).One(&out)
	return out, err
}
func validAppBinding(app core.App, id, collection, provider string) bool {
	if id == "" {
		return true
	}
	if !nativeID.MatchString(id) {
		return false
	}
	m, err := loadMessagingApp(app, id)
	if err != nil || m.Auth != collection {
		return false
	}
	switch provider {
	case "web":
		return m.Platform == "web" || m.Platform == "pwa"
	case "apns":
		return m.Platform == "ios"
	case "fcm", "unifiedpush":
		return m.Platform == "android"
	}
	return false
}
func createMessagingAppHTTP(e *core.RequestEvent) error {
	var in messagingApp
	if e.BindBody(&in) != nil || len(in.Name) > 100 || !(in.Platform == "web" || in.Platform == "pwa" || in.Platform == "android" || in.Platform == "ios") {
		return e.BadRequestError("Choose a supported app platform.", nil)
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Project = e.Request.PathValue("project")
	if in.Project == "" && (!nativeID.MatchString(in.ID) || in.Name == "") {
		return e.BadRequestError("Pass the app identifier and name.", nil)
	}
	if in.Project != "" && (in.Platform == "web" || in.Platform == "pwa") && in.ID == "" {
		in.ID = "web_" + newID()
	}
	if !nativeID.MatchString(in.ID) {
		return e.BadRequestError("Pass a valid app identifier.", nil)
	}
	if in.Name == "" {
		if in.Platform == "web" || in.Platform == "pwa" {
			return e.BadRequestError("Choose a nickname for the web app.", nil)
		}
		in.Name = in.ID
	}
	if in.StoreID != "" && (in.Platform != "ios" || !iosStoreID.MatchString(in.StoreID)) {
		return e.BadRequestError("The optional App Store ID must consist of digits.", nil)
	}
	if in.Project != "" {
		if in.Platform == "android" && !androidIdentifier.MatchString(in.ID) {
			return e.BadRequestError("Use the Android application package name, such as com.example.app.", nil)
		}
		if in.Platform == "ios" && !iosIdentifier.MatchString(in.ID) {
			return e.BadRequestError("Use the iOS bundle ID, such as com.example.app.", nil)
		}
		p, err := loadProject(e.App, in.Project)
		if err != nil {
			return e.NotFoundError("Project not found.", nil)
		}
		in.Auth = p.Auth
		in.Identifier = in.ID
		in.ID = "app_" + newID()
	}
	col, err := e.App.FindCachedCollectionByNameOrId(in.Auth)
	if err != nil || !col.IsAuth() || col.Name == "_superusers" {
		return e.BadRequestError("Choose an app auth collection.", nil)
	}
	in.Auth = col.Id
	in.Created = time.Now().UnixMilli()
	in.Name = strings.TrimSpace(in.Name)
	res, err := e.App.DB().NewQuery(`INSERT OR IGNORE INTO ` + messagingApps + `(id,name,auth,platform,created,project,platform_identifier,store_id) VALUES({:id},{:name},{:auth},{:platform},{:created},{:project},{:identifier},{:store})`).Bind(dbx.Params{"id": in.ID, "name": in.Name, "auth": in.Auth, "platform": in.Platform, "created": in.Created, "project": in.Project, "identifier": in.Identifier, "store": in.StoreID}).Execute()
	if err != nil {
		return e.InternalServerError("Could not create messaging app.", nil)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return router.NewApiError(409, "This app identifier is already registered for the selected platform.", nil)
	}
	return e.JSON(201, in)
}
func listMessagingAppsHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	rows := []messagingApp{}
	if err := e.App.DB().NewQuery(`SELECT id,name,auth,platform,created,project,platform_identifier,store_id FROM ` + messagingApps + ` WHERE ({:project}='' OR project={:project}) ORDER BY created DESC,id LIMIT 200`).Bind(dbx.Params{"project": e.Request.URL.Query().Get("project")}).All(&rows); err != nil {
		return e.InternalServerError("Could not list messaging apps.", nil)
	}
	return e.JSON(200, map[string]any{"items": rows})
}
