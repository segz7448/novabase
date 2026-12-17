package push

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"golang.org/x/oauth2"
)

func createCampaign(t *testing.T, f *fixture, in map[string]any, key string) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(in)
	r := httptest.NewRequest("POST", Base+"/campaigns", bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", key)
	r.Header.Set("Authorization", f.adminToken)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}
func runCampaign(t *testing.T, f *fixture) {
	t.Helper()
	found, err := workCampaign(f.app)
	if !found || err != nil {
		t.Fatalf("campaign did not dispatch: %v %v", found, err)
	}
}
func initMessageCampaign(f *fixture, target, value string) map[string]any {
	return map[string]any{"name": "Fixture campaign", "collection": "users", "target": target, "value": value, "platforms": []string{"web"}, "message": map[string]any{"title": "A local notification", "body": "Fixture only", "data": map[string]any{"fixture": true}, "url": "/inbox"}}
}
func previewCampaign(t *testing.T, f *fixture, input map[string]any, n float64) {
	t.Helper()
	code, out := do(t, f, "POST", Base+"/campaigns/preview", f.adminToken, input)
	if code != 200 || out["devices"] != n {
		t.Fatalf("audience preview %d %v", code, out)
	}
	input["audienceKey"] = out["audienceKey"]
}

func TestClientManifestRegistersAndReceivesCampaign(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	f.app.Store().Set("novabase.push.http", srv.srv.Client())
	// The public manifest contains connection data only. The client's own app
	// user auth token and browser subscription encryption keys stay separate.
	add := map[string]string{"id": "fixture.app", "name": "Fixture app", "platform": "pwa", "collection": "users"}
	if code, _ := do(t, f, "POST", Base+"/apps", f.userToken, add); code != 401 && code != 403 {
		t.Fatalf("app user created project: %d", code)
	}
	if code, data := do(t, f, "POST", Base+"/apps", f.adminToken, add); code != 201 {
		t.Fatalf("create app %d %v", code, data)
	}
	code, file := do(t, f, "GET", Base+"/client-config?platform=pwa&appId=fixture.app", f.adminToken, nil)
	if code != 200 || file["projectId"] != "fixture.app" || file["serverUrl"] != "http://localhost:8090" || file["schema"] != "novabase.messaging.v1" {
		t.Fatalf("manifest %d %v", code, file)
	}
	config, _ := json.Marshal(file)
	for _, forbidden := range []string{"private", "token", "secret", "credential", f.adminToken} {
		if strings.Contains(strings.ToLower(string(config)), strings.ToLower(forbidden)) {
			t.Fatalf("manifest disclosed credential data: %s", forbidden)
		}
	}
	paths := file["paths"].(map[string]any)
	body := map[string]any{"endpoint": srv.srv.URL + "/app", "applicationServerKey": file["vapidPublicKey"], "appId": file["appId"], "keys": map[string]string{"p256dh": sub.pubB64, "auth": sub.authB64}}
	code, installation := do(t, f, "POST", paths["subscription"].(string), f.userToken, body)
	if code != 200 {
		t.Fatalf("register %d %v", code, installation)
	}
	device := installation["id"].(string)
	request := initMessageCampaign(f, "device", device)
	request["appId"] = file["appId"]
	previewCampaign(t, f, request, 1)
	code, queued := createCampaign(t, f, request, "project-send")
	if code != 201 || queued["status"] != "scheduled" {
		t.Fatalf("queue %d %v", code, queued)
	}
	id := queued["id"].(string)
	if code, replay := createCampaign(t, f, request, "project-send"); code != 200 || replay["id"] != id {
		t.Fatalf("retry duplicated campaign %d %v", code, replay)
	}
	runCampaign(t, f)
	drainOne(t, f.app)
	got := srv.received()
	if len(got) != 1 || got[0]["title"] != "A local notification" || got[0]["deviceId"] != device {
		t.Fatalf("confirmed installation did not receive: %v", got)
	}
	receipt := map[string]any{"deliveryId": got[0]["deliveryId"], "deviceId": device, "event": "opened"}
	if code, _ := do(t, f, "POST", paths["receipt"].(string), f.userToken, receipt); code != 204 {
		t.Fatalf("receipt %d", code)
	}
	code, report := do(t, f, "GET", Base+"/campaigns/"+id, f.adminToken, nil)
	if code != 200 {
		t.Fatalf("results %d %v", code, report)
	}
	details := report["deliveries"].([]any)[0].(map[string]any)
	if details["status"] != StatusAccepted || details["openedMs"] == nil || details["appReceivedMs"] != nil {
		t.Fatalf("wrong receipt ladder: %v", details)
	}
}

func TestCampaignScheduleAudienceConsentAndCancel(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	id := subscribe(t, f, srv, sub)
	topic := map[string]string{"deviceId": id, "topic": "status"}
	if code, _ := do(t, f, "POST", Base+"/topics", f.userToken, topic); code != 204 {
		t.Fatalf("topic join %d", code)
	}
	input := initMessageCampaign(f, "topic", "status")
	input["scheduleMs"] = time.Now().Add(time.Hour).UnixMilli()
	previewCampaign(t, f, input, 1)
	code, c := createCampaign(t, f, input, "scheduled-topic")
	if code != 201 {
		t.Fatalf("schedule %d %v", code, c)
	}
	if found, err := workCampaign(f.app); found || err != nil {
		t.Fatalf("schedule ran early: %v %v", found, err)
	}
	if code, _ := do(t, f, "DELETE", Base+"/topics", f.userToken, topic); code != 204 {
		t.Fatalf("topic leave %d", code)
	}
	if _, err := f.app.DB().NewQuery(`UPDATE ` + campaignTable + ` SET schedule=0+{:now} WHERE id={:id}`).Bind(dbx.Params{"id": c["id"], "now": time.Now().UnixMilli()}).Execute(); err != nil {
		t.Fatal(err)
	}
	runCampaign(t, f)
	_, result := do(t, f, "GET", Base+"/campaigns/"+c["id"].(string), f.adminToken, nil)
	if result["campaign"].(map[string]any)["status"] != "empty" {
		t.Fatalf("revoked topic opt-in was not honored: %v", result)
	}
	input = initMessageCampaign(f, "segment", "email = 'push@b.test'")
	previewCampaign(t, f, input, 1)
	code, c = createCampaign(t, f, input, "cancel-campaign")
	if code != 201 {
		t.Fatalf("segment %d %v", code, c)
	}
	if code, _ := do(t, f, "POST", Base+"/campaigns/"+c["id"].(string)+"/cancel", f.adminToken, nil); code != 204 {
		t.Fatalf("cancel %d", code)
	}
	if found, err := workCampaign(f.app); found || err != nil {
		t.Fatalf("canceled campaign ran: %v %v", found, err)
	}
}

func TestCampaignPreviewCannotExpandAfterApproval(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	subscribe(t, f, srv, sub)
	input := initMessageCampaign(f, "user", f.user.Id)
	previewCampaign(t, f, input, 1)
	code, original := createCampaign(t, f, input, "before-new-device")
	if code != 201 {
		t.Fatalf("create %d %v", code, original)
	}
	other := newTestSub(t)
	code, res := do(t, f, "POST", Base+"/subscriptions", f.userToken, map[string]any{"endpoint": srv.srv.URL + "/new", "keys": map[string]string{"p256dh": other.pubB64, "auth": other.authB64}})
	if code != 200 {
		t.Fatalf("second install %d %v", code, res)
	}
	if code, _ := createCampaign(t, f, input, "old-preview"); code != http.StatusConflict {
		t.Fatalf("stale preview accepted: %d", code)
	}
	runCampaign(t, f)
	_, out := do(t, f, "GET", Base+"/campaigns/"+original["id"].(string), f.adminToken, nil)
	if n := len(out["deliveries"].([]any)); n != 1 {
		t.Fatalf("new installation silently appended: %v", out)
	}
}

func TestNativeManifestsRegisterAndSendLocalFixtures(t *testing.T) {
	f := setup(t)
	t.Setenv("NB_PUSH_STORAGE_KEY", strings.Repeat("n", 32))
	observed := make(chan string, 4)
	serv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages:send"):
			m, ok := payload["message"].(map[string]any)
			if !ok || m["token"] != "fixture-native-android-token" {
				t.Errorf("unexpected Android body: %v", payload)
			}
			observed <- "android"
			fmt.Fprint(w, `{"name":"projects/fixture/messages/android"}`)
		case strings.HasPrefix(r.URL.Path, "/3/device/"):
			if payload["aps"] == nil || payload["deliveryId"] == nil {
				t.Errorf("unexpected iOS body: %v", payload)
			}
			observed <- "ios"
			w.WriteHeader(200)
		default:
			t.Errorf("unexpected local send: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer serv.Close()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.app.Store().Set("novabase.push.providers", &providerSet{collection: "users", fcm: &fcmProvider{client: serv.Client(), base: serv.URL, project: "fixture", token: &oauth2.Token{AccessToken: "fixture-only-access", Expiry: time.Now().Add(time.Hour)}}, apns: &apnsProvider{client: serv.Client(), base: serv.URL, team: "TEAMfixture", keyID: "KEYfixture", topic: "com.example.local", key: key}})
	for _, tc := range []struct{ platform, provider, token string }{{"android", "fcm", "fixture-native-android-token"}, {"ios", "apns", strings.Repeat("ab", 32)}} {
		id := "example." + tc.platform
		if code, out := do(t, f, "POST", Base+"/apps", f.adminToken, map[string]string{"id": id, "name": tc.platform + " fixture", "platform": tc.platform, "collection": "users"}); code != 201 {
			t.Fatalf("app %d %v", code, out)
		}
		code, file := do(t, f, "GET", Base+"/client-config?platform="+tc.platform+"&appId="+id, f.adminToken, nil)
		if code != 200 || file["transports"].(map[string]any)[tc.platform] != true {
			t.Fatalf("manifest %d %v", code, file)
		}
		route := file["paths"].(map[string]any)["device"].(string)
		code, d := do(t, f, "POST", route, f.userToken, map[string]any{"appId": file["appId"], "provider": tc.provider, "token": tc.token, "installationSecret": strings.Repeat("p", 43)})
		if code != 200 {
			t.Fatalf("register %s %d %v", tc.platform, code, d)
		}
		in := initMessageCampaign(f, "device", d["id"].(string))
		in["platforms"] = []string{tc.platform}
		in["appId"] = file["appId"]
		previewCampaign(t, f, in, 1)
		if code, x := createCampaign(t, f, in, "manifest-"+tc.platform); code != 201 {
			t.Fatalf("queue %d %v", code, x)
		}
		runCampaign(t, f)
		drainOne(t, f.app)
		select {
		case seen := <-observed:
			if seen != tc.platform {
				t.Fatalf("got %s, wanted %s", seen, tc.platform)
			}
		default:
			t.Fatal("provider fixture received nothing")
		}
	}
}
