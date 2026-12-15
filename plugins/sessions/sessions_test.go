package sessions

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/security"
)

type fixture struct {
	app         *novabase.NovaBase
	h           http.Handler
	adminToken  string
	userToken   string
	userId      string
	userSession string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })

	supers, _ := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	su := core.NewRecord(supers)
	su.Set("email", "sessions-admin@b.test")
	su.SetPassword("password123456")
	if err := app.Save(su); err != nil {
		t.Fatal(err)
	}
	at, _ := su.NewAuthToken()

	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	u := core.NewRecord(users)
	u.Set("email", "u1@b.test")
	u.Set("name", "u1")
	u.SetPassword("password123456")
	if err := app.Save(u); err != nil {
		t.Fatal(err)
	}

	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: r}); err != nil {
		t.Fatal(err)
	}
	h, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{app: app, h: h, adminToken: at, userId: u.Id}
}

func (f *fixture) do(t *testing.T, method, target, token string, body any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, target, reader)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	var parsed map[string]any
	json.Unmarshal(rec.Body.Bytes(), &parsed)
	return rec, parsed
}

func (f *fixture) login(t *testing.T) string {
	t.Helper()
	res, body := f.do(t, "POST", "/api/collections/users/auth-with-password", "", map[string]string{
		"identity": "u1@b.test", "password": "password123456",
	})
	if res.Code != 200 {
		t.Fatalf("login failed: %d %s", res.Code, res.Body.String())
	}
	token, _ := body["token"].(string)
	return token
}

func sidOf(t *testing.T, token string) string {
	t.Helper()
	claims, err := security.ParseUnverifiedJWT(token)
	if err != nil {
		t.Fatal(err)
	}
	sid, _ := claims["sid"].(string)
	return sid
}

func TestLoginCreatesSessionAndSidToken(t *testing.T) {
	f := setup(t)
	token := f.login(t)
	if sid := sidOf(t, token); sid == "" {
		t.Fatal("expected the issued token to carry a sid claim")
	}
	res, body := f.do(t, "GET", Base, token, nil)
	if res.Code != 200 {
		t.Fatalf("list failed: %d", res.Code)
	}
	items, _ := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected 1 session, got %v", body)
	}
	first, _ := items[0].(map[string]any)
	if first["current"] != true || first["record"] != f.userId {
		t.Fatalf("expected the current session for the user, got %v", first)
	}
}

func TestRevokeBlocksToken(t *testing.T) {
	f := setup(t)
	token := f.login(t)
	sid := sidOf(t, token)

	res, _ := f.do(t, "DELETE", Base+"/"+sid, token, nil)
	if res.Code != 204 {
		t.Fatalf("revoke failed: %d %s", res.Code, res.Body.String())
	}

	// the revoked token must now be rejected
	res, _ = f.do(t, "GET", Base, token, nil)
	if res.Code != 401 {
		t.Fatalf("expected 401 after revoke, got %d", res.Code)
	}

	// a fresh login still works
	token2 := f.login(t)
	if sidOf(t, token2) == sid {
		t.Fatal("expected a new session id for the new login")
	}
	res, _ = f.do(t, "GET", Base, token2, nil)
	if res.Code != 200 {
		t.Fatalf("expected the new token to work, got %d", res.Code)
	}
}

func TestRefreshKeepsSession(t *testing.T) {
	f := setup(t)
	token := f.login(t)
	sid := sidOf(t, token)

	res, body := f.do(t, "POST", "/api/collections/users/auth-refresh", token, nil)
	if res.Code != 200 {
		t.Fatalf("refresh failed: %d %s", res.Code, res.Body.String())
	}
	newToken, _ := body["token"].(string)
	if sidOf(t, newToken) != sid {
		t.Fatalf("expected the refreshed token to keep session %s, got %s", sid, sidOf(t, newToken))
	}

	// the refreshed token must work against the guard
	res, _ = f.do(t, "GET", Base, newToken, nil)
	if res.Code != 200 {
		t.Fatalf("expected the refreshed token to pass the guard, got %d", res.Code)
	}

	// revoking the session blocks both tokens
	f.do(t, "DELETE", Base+"/"+sid, newToken, nil)
	for i, tk := range []string{token, newToken} {
		res, _ = f.do(t, "GET", Base, tk, nil)
		if res.Code != 401 {
			t.Fatalf("token %d: expected 401 after session revoke, got %d", i, res.Code)
		}
	}
}

func TestCannotRevokeOthersSession(t *testing.T) {
	f := setup(t)
	token := f.login(t)

	// a second user
	users, _ := f.app.FindCollectionByNameOrId("users")
	u2 := core.NewRecord(users)
	u2.Set("email", "u2@b.test")
	u2.SetPassword("password123456")
	if err := f.app.Save(u2); err != nil {
		t.Fatal(err)
	}
	res, body := f.do(t, "POST", "/api/collections/users/auth-with-password", "", map[string]string{
		"identity": "u2@b.test", "password": "password123456",
	})
	token2, _ := body["token"].(string)

	// u2 tries to revoke u1's session
	res, _ = f.do(t, "DELETE", Base+"/"+sidOf(t, token), token2, nil)
	if res.Code != 404 {
		t.Fatalf("expected 404 revoking another user's session, got %d", res.Code)
	}
	// u2's list only shows their own session
	_, body = f.do(t, "GET", Base, token2, nil)
	items, _ := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected only the caller's session, got %v", body)
	}
}

func TestAdminEndpoints(t *testing.T) {
	f := setup(t)
	token := f.login(t)
	sid := sidOf(t, token)

	// non-superuser is rejected
	res, _ := f.do(t, "GET", Base+"/admin", token, nil)
	if res.Code != 401 && res.Code != 403 {
		t.Fatalf("expected 401/403 for a regular user, got %d", res.Code)
	}

	res, body := f.do(t, "GET", Base+"/admin", f.adminToken, nil)
	if res.Code != 200 {
		t.Fatalf("admin list failed: %d", res.Code)
	}
	items, _ := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected 1 session in admin list, got %v", body)
	}

	res, _ = f.do(t, "DELETE", Base+"/admin/"+sid, f.adminToken, nil)
	if res.Code != 204 {
		t.Fatalf("admin revoke failed: %d", res.Code)
	}
	res, _ = f.do(t, "GET", Base, token, nil)
	if res.Code != 401 {
		t.Fatalf("expected 401 after admin revoke, got %d", res.Code)
	}
}

func TestUntrackedTokenPasses(t *testing.T) {
	f := setup(t)
	// a superuser token has no sid claim and must pass the guard
	res, _ := f.do(t, "GET", "/api/collections/users/records", f.adminToken, nil)
	if res.Code != 200 {
		t.Fatalf("expected the untracked superuser token to pass, got %d", res.Code)
	}
}

func TestSeparateLoginsHaveIndependentSessions(t *testing.T) {
	f := setup(t)
	first := f.login(t)
	second := f.login(t)
	if sidOf(t, first) == sidOf(t, second) {
		t.Fatal("separate logins must get distinct sessions")
	}
	res, _ := f.do(t, "DELETE", Base+"/"+sidOf(t, first), "bEaReR "+first, nil)
	if res.Code != 204 {
		t.Fatalf("revoke: %d", res.Code)
	}
	res, _ = f.do(t, "GET", Base, "bEaReR "+first, nil)
	if res.Code != 401 {
		t.Fatalf("revoked session: %d", res.Code)
	}
	res, _ = f.do(t, "GET", Base, second, nil)
	if res.Code != 200 {
		t.Fatalf("second session: %d", res.Code)
	}
}

func TestStaticTokenRemainsUntrackedOnRefresh(t *testing.T) {
	f := setup(t)
	u, err := f.app.FindRecordById("users", f.userId)
	if err != nil {
		t.Fatal(err)
	}
	token, err := u.NewStaticAuthToken(0)
	if err != nil {
		t.Fatal(err)
	}
	res, body := f.do(t, "POST", "/api/collections/users/auth-refresh", token, nil)
	if res.Code != 200 || body["token"] != token {
		t.Fatalf("static auth refresh: %d", res.Code)
	}
	res, body = f.do(t, "GET", Base, token, nil)
	if res.Code != 200 || len(body["items"].([]any)) != 0 {
		t.Fatalf("static auth sessions: %d %v", res.Code, body)
	}
}

func TestMFAChallengeDoesNotLeaveActiveSession(t *testing.T) {
	f := setup(t)
	users, err := f.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.MFA.Enabled = true
	users.OTP.Enabled = true
	if err := f.app.Save(users); err != nil {
		t.Fatal(err)
	}
	res, body := f.do(t, "POST", "/api/collections/users/auth-with-password", "", map[string]string{"identity": "u1@b.test", "password": "password123456"})
	if res.Code != 401 || body["mfaId"] == nil || body["token"] != nil {
		t.Fatalf("MFA response: %d", res.Code)
	}
	res, body = f.do(t, "GET", Base+"/admin", f.adminToken, nil)
	if res.Code != 200 || len(body["items"].([]any)) != 0 {
		t.Fatalf("unfinished login should not create an active session: %d %v", res.Code, body)
	}
}
