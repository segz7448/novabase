package push

import (
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/security"
	"software.sslmate.com/src/go-pkcs12"
)

const apnsSlotTable = "_nb_messaging_apns_slots"
const apnsProfilePrefix = "project-apns:"

type apnsSlot struct {
	Env      string `db:"environment" json:"environment"`
	Kind     string `db:"kind" json:"kind"`
	Team     string `db:"team" json:"teamId,omitempty"`
	KeyID    string `db:"key_id" json:"keyId,omitempty"`
	Updated  int64  `db:"updated" json:"updatedMs"`
	Cipher   string `db:"encrypted" json:"-"`
	Revision string `db:"revision" json:"-"`
}
type apnsMaterial struct {
	Data     string `json:"data"`
	Password string `json:"password,omitempty"`
}
type cachedSlot struct {
	revision string
	provider *apnsProvider
}
type slotCache struct {
	sync.Mutex
	rows map[string]cachedSlot
}

func initAPNSSlots(app core.App) error {
	app.Store().Set("novabase.apns.slots", &slotCache{rows: map[string]cachedSlot{}})
	_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_messaging_apns_slots (
  app_id TEXT NOT NULL,environment TEXT NOT NULL,kind TEXT NOT NULL,team TEXT NOT NULL,key_id TEXT NOT NULL,
  encrypted TEXT NOT NULL,updated INTEGER NOT NULL,revision TEXT NOT NULL,PRIMARY KEY(app_id,environment,kind));`).Execute()
	return err
}
func registerAPNSSlotRoutes(e *core.ServeEvent) {
	r := e.Router
	r.GET(Base+"/projects/{project}/apps/{app}/apns", listAPNSSlotsHTTP).Bind(apis.RequireSuperuserAuth())
	r.PUT(Base+"/projects/{project}/apps/{app}/apns/{environment}/{kind}", saveAPNSSlotHTTP).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(200<<10))
	r.DELETE(Base+"/projects/{project}/apps/{app}/apns/{environment}/{kind}", deleteAPNSSlotHTTP).Bind(apis.RequireSuperuserAuth())
}
func slotApp(e *core.RequestEvent) (messagingApp, error) {
	m, err := loadMessagingApp(e.App, e.Request.PathValue("app"))
	if err != nil || m.Platform != "ios" || m.Project != e.Request.PathValue("project") || m.Project == "" {
		return messagingApp{}, sql.ErrNoRows
	}
	return m, nil
}
func validAPNSEnv(env string) bool { return env == "sandbox" || env == "production" }
func listAPNSSlotsHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	m, err := slotApp(e)
	if err != nil {
		return e.NotFoundError("iOS app not found in this project.", nil)
	}
	items := []apnsSlot{}
	if err := e.App.DB().NewQuery(`SELECT environment,kind,team,key_id,updated FROM ` + apnsSlotTable + ` WHERE app_id={:app} ORDER BY environment,kind`).Bind(dbx.Params{"app": m.ID}).All(&items); err != nil {
		return e.InternalServerError("Could not load APNs slots.", nil)
	}
	return e.JSON(200, map[string]any{"items": items, "storageReady": len(storageKey(e.App)) == 32})
}
func saveAPNSSlotHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	m, err := slotApp(e)
	if err != nil {
		return e.NotFoundError("iOS app not found in this project.", nil)
	}
	env, kind := e.Request.PathValue("environment"), e.Request.PathValue("kind")
	if !validAPNSEnv(env) || (kind != "key" && kind != "certificate") {
		return e.BadRequestError("Choose a development or production credential slot.", nil)
	}
	var in struct {
		Data     string `json:"data"`
		Password string `json:"password"`
		Team     string `json:"teamId"`
		KeyID    string `json:"keyId"`
	}
	if e.BindBody(&in) != nil || len(in.Password) > 256 {
		return e.BadRequestError("Provide a supported APNs credential file.", nil)
	}
	data, err := base64.StdEncoding.DecodeString(in.Data)
	if err != nil || len(data) == 0 || len(data) > 65536 {
		return e.BadRequestError("Select a supported APNs credential file of 64 KB or less.", nil)
	}
	if kind == "key" {
		in.Password = ""
		if _, err := apnsWithKey(egress(e.App), data, in.Team, in.KeyID, m.Identifier, env); err != nil {
			return e.BadRequestError("Use a valid APNs .p8 signing key, team ID and key ID.", nil)
		}
	} else {
		in.Team = ""
		in.KeyID = ""
		if _, err := parseAPNSCertificate(data, in.Password, m.Identifier); err != nil {
			return e.BadRequestError("Use a matching APNs PEM certificate/private key or a supported PKCS#12 bundle for this bundle ID.", nil)
		}
	}
	secret := storageKey(e.App)
	if len(secret) != 32 {
		return e.BadRequestError("Set the host's 32-byte push encryption key before saving APNs material.", nil)
	}
	blob, _ := json.Marshal(apnsMaterial{Data: in.Data, Password: in.Password})
	cipher, err := security.Encrypt(blob, secret)
	if err != nil {
		return e.InternalServerError("Could not encrypt APNs credential.", nil)
	}
	now := time.Now().UnixMilli()
	_, err = e.App.DB().NewQuery(`INSERT INTO ` + apnsSlotTable + `(app_id,environment,kind,team,key_id,encrypted,updated,revision) VALUES({:app},{:env},{:kind},{:team},{:key},{:encrypted},{:now},{:rev})
  ON CONFLICT(app_id,environment,kind) DO UPDATE SET team=excluded.team,key_id=excluded.key_id,encrypted=excluded.encrypted,updated=excluded.updated,revision=excluded.revision`).Bind(dbx.Params{"app": m.ID, "env": env, "kind": kind, "team": in.Team, "key": in.KeyID, "encrypted": cipher, "now": now, "rev": newID()}).Execute()
	if err != nil {
		return e.InternalServerError("Could not save APNs credential.", nil)
	}
	clearSlotCache(e.App, m.ID, env)
	return e.JSON(200, apnsSlot{Env: env, Kind: kind, Team: in.Team, KeyID: in.KeyID, Updated: now})
}
func deleteAPNSSlotHTTP(e *core.RequestEvent) error {
	m, err := slotApp(e)
	if err != nil {
		return e.NotFoundError("iOS app not found in this project.", nil)
	}
	env, kind := e.Request.PathValue("environment"), e.Request.PathValue("kind")
	if !validAPNSEnv(env) || (kind != "key" && kind != "certificate") {
		return e.BadRequestError("Choose a development or production credential slot.", nil)
	}
	_, err = e.App.DB().NewQuery(`DELETE FROM ` + apnsSlotTable + ` WHERE app_id={:app} AND environment={:env} AND kind={:kind}`).Bind(dbx.Params{"app": m.ID, "env": env, "kind": kind}).Execute()
	if err != nil {
		return e.InternalServerError("Could not remove the credential.", nil)
	}
	clearSlotCache(e.App, m.ID, env)
	return e.NoContent(204)
}
func parseAPNSCertificate(raw []byte, password, topic string) (tls.Certificate, error) {
	pair, err := tls.X509KeyPair(raw, raw)
	if err != nil {
		pk, leaf, intermediates, err := pkcs12.DecodeChain(raw, password)
		if err != nil {
			return tls.Certificate{}, err
		}
		pair = tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: pk, Leaf: leaf}
		for _, cert := range intermediates {
			pair.Certificate = append(pair.Certificate, cert.Raw)
		}
	}
	if pair.Leaf == nil && len(pair.Certificate) > 0 {
		pair.Leaf, _ = x509.ParseCertificate(pair.Certificate[0])
	}
	now := time.Now()
	if pair.Leaf == nil || pair.Leaf.NotAfter.Before(now) || pair.Leaf.NotBefore.After(now) {
		return tls.Certificate{}, errors.New("invalid APNs certificate date")
	}
	// Apple embeds the topic in the UID attribute or as an Apple Push Services CN.
	match := pair.Leaf.Subject.CommonName == topic || pair.Leaf.Subject.CommonName == "Apple Push Services: "+topic || pair.Leaf.Subject.CommonName == "Apple Development IOS Push Services: "+topic || pair.Leaf.Subject.CommonName == "Apple Production IOS Push Services: "+topic
	for _, attribute := range pair.Leaf.Subject.Names {
		if attribute.Type.String() == "0.9.2342.19200300.100.1.1" && attribute.Value == topic {
			match = true
		}
	}
	if !match {
		return tls.Certificate{}, errors.New("certificate topic does not match the registered iOS bundle ID")
	}
	return pair, nil
}
func slotProvider(app core.App, m messagingApp, env string) (*apnsProvider, error) {
	if !validAPNSEnv(env) || m.Platform != "ios" || m.Project == "" {
		return nil, sql.ErrNoRows
	}
	var slot apnsSlot
	err := app.DB().NewQuery(`SELECT environment,kind,team,key_id,updated,encrypted,revision FROM ` + apnsSlotTable + ` WHERE app_id={:app} AND environment={:env} ORDER BY CASE WHEN kind='key' THEN 0 ELSE 1 END LIMIT 1`).Bind(dbx.Params{"app": m.ID, "env": env}).One(&slot)
	if err != nil {
		return nil, err
	}
	cache := app.Store().Get("novabase.apns.slots").(*slotCache)
	cache.Lock()
	defer cache.Unlock()
	tag := m.ID + ":" + env
	if old := cache.rows[tag]; old.provider != nil && old.revision == slot.Revision {
		return old.provider, nil
	}
	if encoded, err := base64.StdEncoding.DecodeString(slot.Cipher); err != nil || len(encoded) < 29 {
		return nil, errors.New("invalid encrypted APNs material")
	}
	raw, err := security.Decrypt(slot.Cipher, storageKey(app))
	if err != nil {
		return nil, err
	}
	var material apnsMaterial
	if json.Unmarshal(raw, &material) != nil {
		return nil, errors.New("invalid APNs material")
	}
	data, err := base64.StdEncoding.DecodeString(material.Data)
	if err != nil {
		return nil, err
	}
	client := egress(app)
	if slot.Kind == "key" {
		provider, err := apnsWithKey(client, data, slot.Team, slot.KeyID, m.Identifier, env)
		if err != nil {
			return nil, err
		}
		if len(cache.rows) >= 128 {
			clear(cache.rows)
		}
		cache.rows[tag] = cachedSlot{revision: slot.Revision, provider: provider}
		return provider, nil
	}
	pair, err := parseAPNSCertificate(data, material.Password, m.Identifier)
	if err != nil {
		return nil, err
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		return nil, errors.New("invalid APNs egress transport")
	}
	transport = transport.Clone()
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}
	if transport.TLSClientConfig != nil {
		tlsConfig = transport.TLSClientConfig.Clone()
		tlsConfig.Certificates = []tls.Certificate{pair}
	}
	transport.TLSClientConfig = tlsConfig
	certClient := &http.Client{Timeout: client.Timeout, Transport: transport, CheckRedirect: client.CheckRedirect}
	provider := &apnsProvider{client: certClient, base: apnsBase(env), topic: m.Identifier}
	if len(cache.rows) >= 128 {
		clear(cache.rows)
	}
	cache.rows[tag] = cachedSlot{revision: slot.Revision, provider: provider}
	return provider, nil
}
func clearSlotCache(app core.App, id, environment string) {
	cache := app.Store().Get("novabase.apns.slots").(*slotCache)
	cache.Lock()
	defer cache.Unlock()
	tag := id + ":" + environment
	if old := cache.rows[tag]; old.provider != nil && old.provider.key == nil {
		old.provider.client.CloseIdleConnections()
	}
	delete(cache.rows, tag)
}
func slotProfile(appID, env string) string { return apnsProfilePrefix + appID + ":" + env }
func hasSlot(app core.App, appID, env string) bool {
	var have int
	if err := app.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM ` + apnsSlotTable + ` WHERE app_id={:id} AND ({:env}='' OR environment={:env}))`).Bind(dbx.Params{"id": appID, "env": env}).Row(&have); err != nil {
		return false
	}
	return have != 0
}
func slotFromProfile(app core.App, id, profile, auth string) (*apnsProvider, error) {
	prefix := apnsProfilePrefix + id + ":"
	if !strings.HasPrefix(profile, prefix) {
		return nil, sql.ErrNoRows
	}
	m, err := loadMessagingApp(app, id)
	if err != nil {
		return nil, err
	}
	if m.Auth != auth {
		return nil, sql.ErrNoRows
	}
	return slotProvider(app, m, strings.TrimPrefix(profile, prefix))
}
