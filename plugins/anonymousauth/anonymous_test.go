package anonymousauth

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/sessions"
)

func TestGuestUpgradePreservesRecordAndRotatesCredential(t *testing.T) {
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	sessions.Register(app)
	Register(app, "users")
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	var confirmationCode string
	app.OnMailerSend().BindFunc(func(e *core.MailerEvent) error {
		if e.Message.Subject == "Confirm your account upgrade" {
			const prefix = "Enter this code in the app to upgrade your guest account: "
			confirmationCode = strings.SplitN(strings.TrimPrefix(e.Message.Text, prefix), "\n", 2)[0]
		}
		return nil
	})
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
	do := func(method, path, token string, body any) (int, map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var parsed map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &parsed)
		return rec.Code, parsed
	}
	status, body := do(http.MethodPost, Base+"/sign-in", "", map[string]string{})
	if status != 200 {
		t.Fatalf("guest sign-in: %d %v", status, body)
	}
	id := body["record"].(map[string]any)["id"].(string)
	guest := body["token"].(string)
	if status, body := do(http.MethodGet, Base+"/status", guest, nil); status != 200 || body["anonymous"] != true {
		t.Fatalf("guest status: %d %v", status, body)
	}
	email := "upgraded@example.test"
	if status, body := do(http.MethodPost, Base+"/upgrade/request", guest, map[string]string{"email": email}); status != 204 {
		t.Fatalf("upgrade request: %d %v", status, body)
	}
	if len(confirmationCode) != 32 {
		t.Fatal("confirmation email was not captured")
	}
	if status, _ := do(http.MethodPost, Base+"/upgrade/confirm", guest, map[string]string{"code": strings.Repeat("z", 32), "password": "synthetic-pass-123"}); status != 400 {
		t.Fatalf("wrong confirmation: %d", status)
	}
	status, body = do(http.MethodPost, Base+"/upgrade/confirm", guest, map[string]string{"code": confirmationCode, "password": "synthetic-pass-123"})
	if status != 200 {
		t.Fatalf("upgrade confirm: %d %v", status, body)
	}
	upgraded := body["record"].(map[string]any)
	upgradedToken := body["token"].(string)
	if upgraded["id"] != id || upgraded["email"] != email || upgraded["verified"] != true {
		t.Fatal("upgrade did not preserve the ID and verify the email")
	}
	if status, _ := do(http.MethodGet, Base+"/status", guest, nil); status != 401 {
		t.Fatalf("old token should no longer be valid: %d", status)
	}
	if status, body := do(http.MethodGet, Base+"/status", upgradedToken, nil); status != 200 || body["anonymous"] != false {
		t.Fatalf("upgraded status: %d %v", status, body)
	}
	if status, _ := do(http.MethodPost, "/api/collections/users/auth-with-password", "", map[string]string{"identity": email, "password": "synthetic-pass-123"}); status != 200 {
		t.Fatalf("permanent sign in: %d", status)
	}
}
