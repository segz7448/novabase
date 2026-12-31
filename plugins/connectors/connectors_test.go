package connectors

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/mailer"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func bootTest(t *testing.T, key string, rt roundTrip) (*novabase.NovaBase, http.Handler, string) {
	t.Helper()
	t.Setenv(KeyEnv, key)
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	if err := Register(app); err != nil {
		t.Fatal(err)
	}
	if rt != nil {
		app.Store().Get(storeKey).(*service).client.Transport = rt
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: router}); err != nil {
		t.Fatal(err)
	}
	handler, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	admin, err := app.FindFirstRecordByData(core.CollectionNameSuperusers, "email", "qa@example.test")
	if err != nil {
		col, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
		if err != nil {
			t.Fatal(err)
		}
		admin = core.NewRecord(col)
		admin.SetEmail("qa@example.test")
		admin.SetPassword("connector-fixture-password")
		if err := app.Save(admin); err != nil {
			t.Fatal(err)
		}
	}
	token, err := admin.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	return app, handler, token
}

func httpTest(t *testing.T, h http.Handler, method, path, token, body string, code int) string {
	t.Helper()
	r := httptest.NewRequest(method, route+path, strings.NewReader(body))
	r.Header.Set("Authorization", token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != code {
		t.Fatalf("%s %s = %d, expected %d: %s", method, path, w.Code, code, w.Body.String())
	}
	return w.Body.String()
}

func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func TestPostmarkMailRoute(t *testing.T) {
	count := 0
	app, h, admin := bootTest(t, strings.Repeat("ca", 32), func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == "https://api.postmarkapp.com/server" && r.Method == "GET" {
			if r.Header.Get("X-Postmark-Server-Token") != "fixture-postmark-token" {
				return response(401, `{}`), nil
			}
			return response(200, `{}`), nil
		}
		if r.URL.String() != "https://api.postmarkapp.com/email" || r.Method != "POST" {
			t.Fatal("wrong Postmark route")
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["From"] == "" || body["Subject"] == "" {
			t.Fatal("Postmark payload shape")
		}
		switch key := r.Header.Get("X-Postmark-Server-Token"); key {
		case publicPostmarkTestToken:
		case "fixture-postmark-token":
			if len(body["Attachments"].([]any)) != 1 {
				t.Fatal("attachment did not reach Postmark")
			}
		default:
			t.Fatal("wrong Postmark key")
		}
		count++
		return response(200, `{"ErrorCode":0,"MessageID":"postmark-fixture-accepted"}`), nil
	})
	httpTest(t, h, "POST", "/postmark/test", admin, "", 200)
	httpTest(t, h, "POST", "/postmark/activate", admin, "", 404)
	httpTest(t, h, "PUT", "/postmark", admin, `{"key":"POSTMARK_API_TEST"}`, 400)
	httpTest(t, h, "PUT", "/postmark", admin, `{"key":"bad-token"}`, 502)
	httpTest(t, h, "PUT", "/postmark", admin, `{"key":"fixture-postmark-token"}`, 204)
	if got, _ := activeMailer(app); got != "" {
		t.Fatal("saving silently changes mail route")
	}
	httpTest(t, h, "POST", "/postmark/activate", admin, "", 204)
	err := app.NewMailClient().Send(&mailer.Message{From: mail.Address{Address: "qa@example.test"}, To: []mail.Address{{Address: "receiver@example.test"}}, Subject: "Fixture", Text: "Local contract test", Attachments: map[string]io.Reader{"proof.txt": strings.NewReader("payload")}})
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatal("mail hook failed")
	}
	httpTest(t, h, "DELETE", "/postmark", admin, "", 204)
	if got, err := activeMailer(app); err != nil || got != "" {
		t.Fatal("disconnect left a dangling mail route")
	}
}

func TestEncryptedConnectorStorageAndRedaction(t *testing.T) {
	const key = "not-a-real-provider-key"
	app, h, admin := bootTest(t, strings.Repeat("01", 32), func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://api.postmarkapp.com/server" || r.Header.Get("X-Postmark-Server-Token") != key {
			t.Fatal("unexpected provider request")
		}
		return response(200, `{}`), nil
	})
	blob := `{"key":"` + key + `"}`
	httpTest(t, h, "GET", "", "", "", 401)
	httpTest(t, h, "PUT", "/postmark", "", blob, 401)
	httpTest(t, h, "POST", "/postmark/test", "", "", 401)
	httpTest(t, h, "PUT", "/postmark", admin, blob, 204)
	var first, second []byte
	query := `SELECT payload FROM _nb_connector_config WHERE id='postmark'`
	if err := app.DB().NewQuery(query).Row(&first); err != nil {
		t.Fatal(err)
	}
	httpTest(t, h, "PUT", "/postmark", admin, blob, 204)
	if err := app.DB().NewQuery(query).Row(&second); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, second) || bytes.Contains(second, []byte(key)) {
		t.Fatal("configuration is not encrypted with a fresh nonce")
	}
	status := httpTest(t, h, "GET", "", admin, "", 200)
	if !strings.Contains(status, `"id":"postmark"`) || strings.Contains(status, key) {
		t.Fatal("incorrect status redaction")
	}
	p := app.Store().Get(storeKey).(*service)
	if _, err := p.vault.aead.Open(nil, nil, second, associatedData("different")); err == nil {
		t.Fatal("ciphertext not bound to connector")
	}
	t.Setenv(KeyEnv, strings.Repeat("23", 32))
	wrong, err := loadVault()
	if err != nil {
		t.Fatal(err)
	}
	var c emailConfig
	if err := wrong.read(app, "postmark", &c); !errors.Is(err, errDecrypt) {
		t.Fatalf("wrong key returned %v", err)
	}
	if _, err := app.DB().NewQuery(`UPDATE _nb_connector_config SET payload=zeroblob(50) WHERE id='postmark'`).Execute(); err != nil {
		t.Fatal(err)
	}
	httpTest(t, h, "POST", "/postmark/activate", admin, "", 503)
}

func TestConnectorMissingKey(t *testing.T) {
	app, h, admin := bootTest(t, "", func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected provider request")
		return nil, errors.New("unexpected request")
	})
	httpTest(t, h, "PUT", "/postmark", admin, `{"key":"fixture-postmark-token"}`, 503)
	if got := app.Store().Get(storeKey).(*service).initialized.Load(); got {
		t.Fatal("keyless fresh install created connector store")
	}
	httpTest(t, h, "GET", "", admin, "", 200)
}

func TestTelegramContractAndEncryptedStore(t *testing.T) {
	const token = "12345:abcdefghijklmnopqrstuvwxyz"
	sent := 0
	app, h, admin := bootTest(t, strings.Repeat("1a", 32), func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "api.telegram.org" || r.Method != "POST" {
			t.Fatal("wrong Telegram route")
		}
		var m struct {
			Chat int64  `json:"chat_id"`
			Text string `json:"text"`
		}
		if json.NewDecoder(r.Body).Decode(&m) != nil || m.Chat != -100987654321 {
			t.Fatal("Telegram payload shape")
		}
		switch r.URL.Path {
		case "/bot" + token + "/getChat":
			return response(200, `{"ok":true,"result":{"id":-100987654321}}`), nil
		case "/bot" + token + "/sendMessage":
			if m.Text != "NovaBase connector test." {
				t.Fatal("incorrect test message")
			}
			sent++
			return response(200, `{"ok":true,"result":{"message_id":37,"chat":{"id":-100987654321}}}`), nil
		default:
			t.Fatal("wrong Telegram method")
			return nil, nil
		}
	})
	blob := `{"token":"` + token + `","chatId":"-100987654321"}`
	httpTest(t, h, "GET", "", "", "", 401)
	httpTest(t, h, "PUT", "/telegram", "", blob, 401)
	httpTest(t, h, "POST", "/telegram/test", "", "", 401)
	httpTest(t, h, "PUT", "/telegram", admin, `{"token":"bogus","chatId":"-10"}`, 400)
	httpTest(t, h, "PUT", "/telegram", admin, blob, 204)
	var first, second []byte
	query := `SELECT payload FROM _nb_connector_config WHERE id='telegram'`
	if err := app.DB().NewQuery(query).Row(&first); err != nil {
		t.Fatal(err)
	}
	httpTest(t, h, "PUT", "/telegram", admin, blob, 204)
	if err := app.DB().NewQuery(query).Row(&second); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, second) || bytes.Contains(second, []byte(token)) || bytes.Contains(second, []byte("-100987654321")) {
		t.Fatal("config was not encrypted with a fresh nonce")
	}
	status := httpTest(t, h, "GET", "", admin, "", 200)
	if !strings.Contains(status, `"id":"telegram"`) || strings.Contains(status, token) || strings.Contains(status, "-100987654321") {
		t.Fatal("incorrect status redaction")
	}
	p := app.Store().Get(storeKey).(*service)
	if _, err := p.vault.aead.Open(nil, nil, second, associatedData("postmark")); err == nil {
		t.Fatal("ciphertext not bound to connector")
	}
	httpTest(t, h, "POST", "/telegram/test", admin, "", 200)
	if sent != 1 {
		t.Fatal("wrong send count")
	}
	if _, err := app.DB().NewQuery(`UPDATE _nb_connector_config SET payload=zeroblob(50) WHERE id='telegram'`).Execute(); err != nil {
		t.Fatal(err)
	}
	httpTest(t, h, "POST", "/telegram/test", admin, "", 503)
	httpTest(t, h, "DELETE", "/telegram", admin, "", 204)
	httpTest(t, h, "POST", "/telegram/test", admin, "", 404)
}
