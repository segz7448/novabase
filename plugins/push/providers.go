package push

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/security"
	"golang.org/x/oauth2"
	oauthjwt "golang.org/x/oauth2/jwt"
)

var (
	nativeID   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	fcmToken   = regexp.MustCompile(`^[A-Za-z0-9:_-]+$`)
	apnsToken  = regexp.MustCompile(`^[0-9a-f]{32,256}$`)
	proofShape = regexp.MustCompile(`^[A-Za-z0-9_-]{43,128}$`)
)

type providerSet struct {
	fcm        *fcmProvider
	apns       *apnsProvider
	collection string
}

type fcmProvider struct {
	client        *http.Client
	base, project string
	oauth         oauthjwt.Config
	mu            sync.Mutex
	token         *oauth2.Token
}
type apnsProvider struct {
	client                   *http.Client
	base, team, keyID, topic string
	key                      *ecdsa.PrivateKey
	mu                       sync.Mutex
	token                    string
	signed                   time.Time
}

func readKeyFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 65537))
	if len(b) > 65536 {
		return nil, errors.New("key file exceeds limit")
	}
	return b, err
}

func configureProviders(app core.App) {
	ps := &providerSet{collection: strings.TrimSpace(os.Getenv("NB_PUSH_NATIVE_COLLECTION"))}
	client := egress(app)
	if path := os.Getenv("NB_PUSH_FCM_SERVICE_ACCOUNT_FILE"); path != "" && ps.collection != "" {
		if p, err := newFCM(client, path, os.Getenv("NB_PUSH_FCM_PROJECT")); err == nil {
			ps.fcm = p
		} else {
			app.Logger().Warn("FCM push disabled", "reason", "invalid provider configuration")
		}
	}
	if path := os.Getenv("NB_PUSH_APNS_KEY_FILE"); path != "" && ps.collection != "" {
		if p, err := newAPNS(client, path, os.Getenv("NB_PUSH_APNS_TEAM"), os.Getenv("NB_PUSH_APNS_KEY_ID"), os.Getenv("NB_PUSH_APNS_TOPIC"), os.Getenv("NB_PUSH_APNS_ENV")); err == nil {
			ps.apns = p
		} else {
			app.Logger().Warn("APNs push disabled", "reason", "invalid provider configuration")
		}
	}
	app.Store().Set("novabase.push.providers", ps)
}

func providers(app core.App) *providerSet {
	return app.Store().Get("novabase.push.providers").(*providerSet)
}

func newFCM(client *http.Client, path, project string) (*fcmProvider, error) {
	b, err := readKeyFile(path)
	if err != nil {
		return nil, err
	}
	var service struct {
		Type    string `json:"type"`
		Project string `json:"project_id"`
		Email   string `json:"client_email"`
		Key     string `json:"private_key"`
		KeyID   string `json:"private_key_id"`
	}
	if json.Unmarshal(b, &service) != nil || service.Type != "service_account" || !strings.Contains(service.Email, "@") || service.Key == "" {
		return nil, errors.New("expected a service account credential")
	}
	if project == "" {
		project = service.Project
	}
	if !nativeID.MatchString(project) {
		return nil, errors.New("invalid FCM project")
	}
	return &fcmProvider{client: client, base: "https://fcm.googleapis.com", project: project, oauth: oauthjwt.Config{
		Email: service.Email, PrivateKey: []byte(service.Key), PrivateKeyID: service.KeyID, TokenURL: "https://oauth2.googleapis.com/token", Scopes: []string{"https://www.googleapis.com/auth/firebase.messaging"},
	}}, nil
}

func apnsBase(environment string) string {
	if environment == "sandbox" {
		return "https://api.sandbox.push.apple.com"
	}
	return "https://api.push.apple.com"
}
func newAPNS(client *http.Client, path, team, keyID, topic, environment string) (*apnsProvider, error) {
	b, err := readKeyFile(path)
	if err != nil {
		return nil, err
	}
	return apnsWithKey(client, b, team, keyID, topic, environment)
}
func apnsWithKey(client *http.Client, b []byte, team, keyID, topic, environment string) (*apnsProvider, error) {
	if !nativeID.MatchString(team) || !nativeID.MatchString(keyID) || !nativeID.MatchString(topic) || !validAPNSEnv(environment) {
		return nil, errors.New("invalid APNs team/key ID/topic/environment")
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, errors.New("invalid APNs key")
	}
	material, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := material.(*ecdsa.PrivateKey)
	if err != nil || !ok || key.Curve.Params().Name != "P-256" {
		return nil, errors.New("expected APNs P-256 PKCS8 key")
	}
	return &apnsProvider{client: client, base: apnsBase(environment), team: team, keyID: keyID, topic: topic, key: key}, nil
}

func (p *fcmProvider) bearer(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.token.Valid() {
		return p.token.AccessToken, nil
	}
	t, err := p.oauth.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, p.client)).Token()
	if err != nil {
		return "", err
	}
	p.token = t
	return t.AccessToken, nil
}
func (p *apnsProvider) bearer() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if p.token != "" && now.Sub(p.signed) < 45*time.Minute {
		return p.token, nil
	}
	t := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"iss": p.team, "iat": now.Unix()})
	t.Header["kid"] = p.keyID
	value, err := t.SignedString(p.key)
	if err == nil {
		p.token = value
		p.signed = now
	}
	return value, err
}

func (p *providerSet) profile(provider string) string {
	switch provider {
	case "fcm":
		if p.fcm != nil {
			return p.fcm.project
		}
	case "apns":
		if p.apns != nil {
			return p.apns.team + ":" + p.apns.topic + ":" + p.apns.base
		}
	}
	return ""
}

func nativeAuth(app core.App, who user, p *providerSet) bool {
	if p.collection == "" {
		return false
	}
	col, err := app.FindCachedCollectionByNameOrId(p.collection)
	return err == nil && col.Id == who.collection
}

type nativeDevice struct {
	ID       string `db:"id" json:"id"`
	Provider string `db:"provider" json:"provider"`
	Target   string `db:"target" json:"-"`
	Profile  string `db:"profile" json:"-"`
	Created  int64  `db:"created" json:"createdMs"`
	AppID    string `db:"app_id" json:"appId,omitempty"`
}

func transmitNative(ctx context.Context, app core.App, row claim, params dbx.Params, content map[string]json.RawMessage, opt SendOptions) DeliveryResult {
	var d nativeDevice
	err := app.DB().NewQuery(`SELECT id,provider,target,profile,created,app_id FROM ` + deviceTable + ` WHERE id={:id} AND auth={:c} AND recipient={:r}`).Bind(params).One(&d)
	if errors.Is(err, sql.ErrNoRows) {
		return DeliveryResult{Status: StatusGone, Error: "installation no longer registered"}
	}
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "could not load installation", retry: true}
	}
	ps := providers(app)
	apns := ps.apns
	if d.Provider == "apns" && strings.HasPrefix(d.Profile, apnsProfilePrefix) {
		apns, err = slotFromProfile(app, d.AppID, d.Profile, row.Auth)
		if err != nil {
			return DeliveryResult{Status: StatusFailed, Error: "iOS app transport disabled or credential cannot be opened"}
		}
	} else if !nativeAuth(app, user{row.Auth, row.Recipient}, ps) || ps.profile(d.Provider) != d.Profile {
		return DeliveryResult{Status: StatusFailed, Error: "installation transport profile disabled or changed"}
	}
	if decoded, err := base64.StdEncoding.DecodeString(d.Target); err != nil || len(decoded) < 29 {
		return DeliveryResult{Status: StatusFailed, Error: "installation token cannot be decrypted"}
	}
	var plaintext []byte
	plaintext, err = security.Decrypt(d.Target, storageKey(app))
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "installation token cannot be decrypted"}
	}
	switch d.Provider {
	case "fcm":
		return ps.fcm.send(ctx, string(plaintext), content, opt)
	case "apns":
		return apns.send(ctx, string(plaintext), content, opt, row.Expires, row.ID)
	}
	return DeliveryResult{Status: StatusFailed, Error: "transport is not configured"}
}

func textValue(m map[string]json.RawMessage, key string) string {
	var v string
	_ = json.Unmarshal(m[key], &v)
	return v
}

func (p *fcmProvider) send(ctx context.Context, target string, content map[string]json.RawMessage, opt SendOptions) DeliveryResult {
	bearer, err := p.bearer(ctx)
	if err != nil {
		var response *oauth2.RetrieveError
		if errors.As(err, &response) && response.Response != nil {
			return DeliveryResult{Status: StatusFailed, HTTPStatus: response.Response.StatusCode, Error: "FCM OAuth exchange rejected", retry: transient(response.Response.StatusCode), retryAfter: retryAfter(response.Response.Header.Get("Retry-After"))}
		}
		return DeliveryResult{Status: StatusFailed, Error: "FCM OAuth exchange failed", retry: true}
	}
	priority := "NORMAL"
	if opt.Urgency == "high" {
		priority = "HIGH"
	}
	specific := map[string]string{}
	for k, field := range map[string]string{"tag": "tag", "channel_id": "androidChannel", "click_action": "androidAction"} {
		if v := textValue(content, field); v != "" {
			specific[k] = v
		}
	}
	android := map[string]any{"ttl": strconv.Itoa(opt.TTL) + "s", "priority": priority, "notification": specific}
	if opt.Topic != "" {
		android["collapse_key"] = opt.Topic
	}
	data := map[string]string{"deliveryId": textValue(content, "deliveryId"), "deviceId": textValue(content, "deviceId")}
	if raw := content["data"]; len(raw) > 0 {
		data["data"] = string(raw)
	}
	if url := textValue(content, "url"); url != "" {
		data["url"] = url
	}
	notification := map[string]string{"title": textValue(content, "title"), "body": textValue(content, "body")}
	if image := textValue(content, "image"); image != "" {
		notification["image"] = image
	}
	contentBytes, _ := json.Marshal(map[string]any{"notification": notification, "data": data})
	if len(contentBytes) > 4096 {
		return DeliveryResult{Status: StatusFailed, Error: "FCM payload exceeds size limit"}
	}
	msg := map[string]any{"message": map[string]any{"token": target, "notification": notification, "android": android, "data": data}}
	req, err := jsonRequest(ctx, p.base+"/v1/projects/"+p.project+"/messages:send", msg)
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "invalid FCM request"}
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := p.client.Do(req)
	if err != nil {
		return DeliveryResult{Status: StatusUnknown, Error: "FCM send outcome unknown", retry: true}
	}
	defer resp.Body.Close()
	var out struct {
		Name  string `json:"name"`
		Error struct {
			Details []struct {
				Type string `json:"@type"`
				Code string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&out)
	code := resp.StatusCode
	if code >= 200 && code < 300 {
		return DeliveryResult{Status: StatusAccepted, HTTPStatus: code, ProviderID: safeProviderID(out.Name)}
	}
	for _, d := range out.Error.Details {
		if code == 404 && d.Type == "type.googleapis.com/google.firebase.fcm.v1.FcmError" && d.Code == "UNREGISTERED" {
			return DeliveryResult{Status: StatusGone, HTTPStatus: code, Error: "FCM installation unregistered"}
		}
	}
	if code == 401 {
		p.mu.Lock()
		if p.token != nil && p.token.AccessToken == bearer {
			p.token = nil
		}
		p.mu.Unlock()
	}
	return DeliveryResult{Status: StatusFailed, HTTPStatus: code, Error: "FCM rejected request", retry: transient(code) || code == 401, retryAfter: retryAfter(resp.Header.Get("Retry-After"))}
}

func (p *apnsProvider) send(ctx context.Context, target string, content map[string]json.RawMessage, opt SendOptions, expires int64, id string) DeliveryResult {
	bearer := ""
	var err error
	if p.key != nil {
		bearer, err = p.bearer()
	}
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "could not sign APNs provider token"}
	}
	aps := map[string]any{"alert": map[string]string{"title": textValue(content, "title"), "body": textValue(content, "body")}}
	if v := textValue(content, "iosSound"); v != "" {
		aps["sound"] = v
	}
	if v := textValue(content, "iosCategory"); v != "" {
		aps["category"] = v
	}
	if textValue(content, "image") != "" {
		aps["mutable-content"] = 1
	}
	content["aps"], _ = json.Marshal(aps)
	// Remove image and tag hints handled differently by native iOS apps.
	for _, key := range []string{"title", "body", "icon", "badge", "tag", "iosSound", "iosCategory", "androidChannel", "androidAction"} {
		delete(content, key)
	}
	raw, err := json.Marshal(content)
	if err != nil || len(raw) > 4096 {
		return DeliveryResult{Status: StatusFailed, Error: "APNs payload exceeds size limit"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base+"/3/device/"+target, bytes.NewReader(raw))
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "invalid APNs request"}
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "bearer "+bearer)
	}
	req.Header.Set("apns-topic", p.topic)
	req.Header.Set("apns-push-type", "alert")
	priority := "5"
	if opt.Urgency == "high" {
		priority = "10"
	}
	req.Header.Set("apns-priority", priority)
	end := "0"
	if opt.TTL > 0 {
		end = strconv.FormatInt((expires+999)/1000, 10)
	}
	req.Header.Set("apns-expiration", end)
	if opt.Topic != "" {
		req.Header.Set("apns-collapse-id", opt.Topic)
	}
	if idShape.MatchString(id) {
		req.Header.Set("apns-id", id[:8]+"-"+id[8:12]+"-"+id[12:16]+"-"+id[16:20]+"-"+id[20:])
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return DeliveryResult{Status: StatusUnknown, Error: "APNs send outcome unknown", retry: true}
	}
	defer resp.Body.Close()
	code := resp.StatusCode
	if code == 200 {
		return DeliveryResult{Status: StatusAccepted, HTTPStatus: code, ProviderID: safeProviderID(resp.Header.Get("apns-id"))}
	}
	var body struct {
		Reason    string `json:"reason"`
		Timestamp int64  `json:"timestamp"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body)
	if code == 410 && body.Reason == "Unregistered" {
		return DeliveryResult{Status: StatusGone, HTTPStatus: code, Error: "APNs installation unregistered"}
	}
	if code == 403 && body.Reason == "ExpiredProviderToken" {
		p.mu.Lock()
		if p.token == bearer {
			p.token = ""
		}
		p.mu.Unlock()
	}
	return DeliveryResult{Status: StatusFailed, HTTPStatus: code, Error: "APNs rejected request", retry: transient(code) || (code == 403 && body.Reason == "ExpiredProviderToken"), retryAfter: retryAfter(resp.Header.Get("Retry-After"))}
}

func jsonRequest(ctx context.Context, url string, v any) (*http.Request, error) {
	payload, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err == nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, err
}

var providerMessageID = regexp.MustCompile(`^[A-Za-z0-9._:/%+-]{1,256}$`)

func safeProviderID(s string) string {
	if providerMessageID.MatchString(s) {
		return s
	}
	return ""
}
