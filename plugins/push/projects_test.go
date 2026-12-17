package push

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newProjectTest(t *testing.T, f *fixture, id string) map[string]any {
	t.Helper()
	code, project := do(t, f, "POST", Base+"/projects", f.adminToken, map[string]string{"id": id, "name": "Project " + id, "collection": "users"})
	if code != 201 {
		t.Fatalf("project status: %d", code)
	}
	return project
}
func newProjectAppTest(t *testing.T, f *fixture, pID, identifier, platform string) map[string]any {
	t.Helper()
	code, record := do(t, f, "POST", Base+"/projects/"+pID+"/apps", f.adminToken, map[string]string{"id": identifier, "name": platform + " test", "platform": platform})
	if code != 201 || record["projectId"] != pID || record["identifier"] != identifier || record["id"] == identifier {
		t.Fatalf("app not linked: %d %v", code, record)
	}
	return record
}
func readPlist(t *testing.T, f *fixture, path string) (*httptest.ResponseRecorder, map[string]string) {
	t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Authorization", f.adminToken)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	out := map[string]string{}
	d := xml.NewDecoder(w.Body)
	key := ""
	for {
		tok, err := d.Token()
		if err != nil {
			break
		}
		if start, ok := tok.(xml.StartElement); ok && (start.Name.Local == "key" || start.Name.Local == "string") {
			var value string
			if err := d.DecodeElement(&value, &start); err != nil {
				t.Fatal(err)
			}
			if start.Name.Local == "key" {
				key = value
			} else if key != "" {
				out[key] = value
				key = ""
			}
		}
	}
	return w, out
}

func TestProjectsDownloadThreePublicPlatformConfigs(t *testing.T) {
	f := setup(t)
	project := newProjectTest(t, f, "orders")
	other := newProjectTest(t, f, "other")
	if project["vapidPublicKey"] == other["vapidPublicKey"] || project["projectNumber"] == other["projectNumber"] || project["publicClientKey"] == other["publicClientKey"] {
		t.Fatal("project VAPID keys are shared")
	}
	web := newProjectAppTest(t, f, "orders", "orders-web", "pwa")
	android := newProjectAppTest(t, f, "orders", "com.example.orders", "android")
	ios := newProjectAppTest(t, f, "orders", "com.example.orders", "ios")
	otherAndroid := newProjectAppTest(t, f, "other", "com.example.orders", "android")
	if android["id"] == otherAndroid["id"] {
		t.Fatal("project app IDs collide")
	}
	code, overview := do(t, f, "GET", Base+"/projects/orders", f.adminToken, nil)
	if code != 200 || len(overview["apps"].([]any)) != 3 {
		t.Fatalf("project overview: %d %+v", code, overview)
	}
	var urls = map[string]any{"web": web["id"], "and": android["id"]}
	for platform, appID := range urls {
		route := Base + "/projects/orders/apps/" + appID.(string) + "/config"
		code, payload := do(t, f, "GET", route, f.adminToken, nil)
		if code != 200 {
			t.Fatalf("bootstrap %s: %d", platform, code)
		}
		serialized, _ := json.Marshal(payload)
		for _, secret := range []string{"private_key", "credential", "access_token", "nbmsg_", "vapidPublicKey", f.adminToken} {
			if strings.Contains(string(serialized), secret) {
				t.Fatalf("client bootstrap includes credential material: %s", platform)
			}
		}
		if platform == "web" && (payload["projectId"] != "orders" || payload["appId"] != appID || payload["serverUrl"] != "http://localhost:8090" || payload["authDomain"] != "localhost:8090" || payload["publicClientKey"] != project["publicClientKey"] || payload["messagingSenderId"] != project["projectNumber"] || payload["storageUrl"] != "http://localhost:8090/api/files") {
			t.Fatalf("web payload %+v", payload)
		}
		if platform == "and" {
			p := payload["project_info"].(map[string]any)
			c := payload["client"].([]any)[0].(map[string]any)["client_info"].(map[string]any)
			if p["project_id"] != "orders" || p["project_number"] != project["projectNumber"] || c["app_id"] != appID || c["android_client_info"].(map[string]any)["package_name"] != "com.example.orders" || payload["client"].([]any)[0].(map[string]any)["api_key"].([]any)[0].(map[string]any)["current_key"] != project["publicClientKey"] {
				t.Fatalf("android payload %+v", payload)
			}
		}
		if code, _ := do(t, f, "GET", route, f.userToken, nil); code != 401 && code != 403 {
			t.Fatalf("ordinary user downloaded config from administration API: %d", code)
		}
	}
	recorder, plist := readPlist(t, f, Base+"/projects/orders/apps/"+ios["id"].(string)+"/config")
	if recorder.Code != 200 || recorder.Header().Get("Content-Type") != "application/x-plist" || !strings.Contains(recorder.Header().Get("Content-Disposition"), "NovaBaseService-Info.plist") || plist["APP_ID"] != ios["id"] || plist["PROJECT_ID"] != "orders" || plist["BUNDLE_ID"] != "com.example.orders" || plist["PLIST_VERSION"] != "1" || plist["PUBLIC_CLIENT_KEY"] != project["publicClientKey"] || plist["MESSAGING_SENDER_ID"] != project["projectNumber"] {
		t.Fatalf("invalid plist %d %v", recorder.Code, plist)
	}
	if code, _ := do(t, f, "GET", Base+"/projects/other/apps/"+ios["id"].(string)+"/config", f.adminToken, nil); code != 404 {
		t.Fatalf("cross-project app resolved: %d", code)
	}
	for _, endpoint := range []string{"/campaigns", "/installations"} {
		_, data := do(t, f, "GET", Base+endpoint, f.adminToken, nil)
		if len(data["items"].([]any)) != 0 {
			t.Fatalf("bootstrapping created %s effects", endpoint)
		}
	}
}

func TestProjectCredentialCanQueueOnlyItsOwnAppAndRevokes(t *testing.T) {
	f := setup(t)
	p := newProjectTest(t, f, "orders")
	other := newProjectTest(t, f, "other")
	web := newProjectAppTest(t, f, "orders", "orders-web", "web")
	otherApp := newProjectAppTest(t, f, "other", "other-web", "web")
	appID := web["id"].(string)
	code, keyData := do(t, f, "GET", Base+"/apps/"+appID+"/vapid-key", "", nil)
	if code != 200 || keyData["publicKey"] != p["vapidPublicKey"] {
		t.Fatalf("project public key not issued: %d", code)
	}
	sub := newTestSub(t)
	fixture := newPushServer(t, sub)
	f.app.Store().Set("novabase.push.http", fixture.srv.Client())
	body := map[string]any{"endpoint": fixture.srv.URL + "/project", "appId": appID, "applicationServerKey": other["vapidPublicKey"], "keys": map[string]string{"p256dh": sub.pubB64, "auth": sub.authB64}}
	if code, _ := do(t, f, "POST", Base+"/subscriptions", f.userToken, body); code != 400 {
		t.Fatalf("cross-project VAPID used: %d", code)
	}
	body["applicationServerKey"] = keyData["publicKey"]
	reg := func(clientKey string) int {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", Base+"/subscriptions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", f.userToken)
		req.Header.Set("X-NovaBase-Client-Key", clientKey)
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, req)
		return w.Code
	}
	if code := reg(other["publicClientKey"].(string)); code != 400 {
		t.Fatalf("cross-project client key used: %d", code)
	}
	if code := reg(p["publicClientKey"].(string)); code != 200 {
		t.Fatalf("valid project registration: %d", code)
	}
	_, rotated := do(t, f, "POST", Base+"/projects/orders/vapid/rotate", f.adminToken, nil)
	if rotated["publicKey"] == nil || rotated["publicKey"] == keyData["publicKey"] {
		t.Fatal("project key did not rotate")
	}
	cURL := Base + "/projects/orders/credentials"
	code, data := do(t, f, "POST", cURL, f.adminToken, map[string]string{"name": "Testing server only"})
	if code != 201 {
		t.Fatalf("issue credential %d", code)
	}
	key := data["key"].(string)
	id := data["credential"].(map[string]any)["id"].(string)
	code, list := do(t, f, "GET", cURL, f.adminToken, nil)
	encoded, _ := json.Marshal(list)
	if code != 200 || strings.Contains(string(encoded), key) {
		t.Fatal("server credential was retrievable")
	}
	send := func(project, app string) int {
		body, _ := json.Marshal(map[string]any{"appId": app, "recipient": f.user.Id, "message": map[string]string{"title": "Project test"}})
		req := httptest.NewRequest("POST", Base+"/projects/"+project+"/send", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "project-test")
		req.Header.Set("X-NovaBase-Messaging-Key", key)
		response := httptest.NewRecorder()
		f.h.ServeHTTP(response, req)
		return response.Code
	}
	req := httptest.NewRequest("POST", Base+"/projects/orders/send", nil)
	req.Header.Set("X-NovaBase-Client-Key", p["publicClientKey"].(string))
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatalf("public client key was accepted as a sender key: %d", w.Code)
	}
	if code := send("other", otherApp["id"].(string)); code != 401 {
		t.Fatalf("key sent in another project: %d", code)
	}
	if code := send("orders", otherApp["id"].(string)); code != 404 {
		t.Fatalf("key sent for another project app: %d", code)
	}
	if code := send("orders", appID); code != 201 {
		t.Fatalf("could not queue scoped project send: %d", code)
	}
	if code := send("orders", appID); code != 200 {
		t.Fatalf("scoped send replay not idempotent: %d", code)
	}
	drainOne(t, f.app)
	code, metrics := do(t, f, "GET", Base+"/metrics?project=orders", f.adminToken, nil)
	if code != 200 || len(metrics["items"].([]any)) != 1 {
		t.Fatalf("project activity not available: %d %v", code, metrics)
	}
	code, metrics = do(t, f, "GET", Base+"/metrics?project=other", f.adminToken, nil)
	if code != 200 || len(metrics["items"].([]any)) != 0 {
		t.Fatalf("scoped project activity leaked: %d %v", code, metrics)
	}
	if fixture.callCount() != 1 || !strings.HasSuffix(fixture.headers[0].Get("Authorization"), ",k="+keyData["publicKey"].(string)) {
		t.Fatal("rotated key broke a registered app's existing subscription")
	}
	if code, _ := do(t, f, "DELETE", cURL+"/"+id, f.adminToken, nil); code != http.StatusNoContent {
		t.Fatalf("revoke %d", code)
	}
	if code := send("orders", appID); code != 401 {
		t.Fatalf("revoked key still sent: %d", code)
	}
}
