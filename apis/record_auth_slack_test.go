package apis_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/security"
)

func TestSlackOIDCLocal(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := json.NewEncoder(w)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/keys":
			out.Encode(map[string]any{"keys": []any{map[string]string{"kid": "fixture", "kty": "RSA", "alg": "RS256", "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()), "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes())}}})
		case "/token":
			r.ParseForm()
			verifier := r.Form.Get("code_verifier")
			if r.Method != "POST" || len(verifier) != 43 || r.Form.Get("redirect_uri") != "https://example.test/callback" {
				t.Error("unexpected Slack token exchange")
			}
			nonce := security.S256Challenge(verifier)
			if r.Form.Get("code") == "with-wrong-nonce" {
				nonce = "wrong"
			}
			claims := jwt.MapClaims{"iss": "https://slack.com", "aud": "client", "exp": time.Now().Add(time.Minute).Unix(), "iat": time.Now().Unix(), "sub": "user-fixture", "nonce": nonce}
			token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
			token.Header["kid"] = "fixture"
			text, err := token.SignedString(key)
			if err != nil {
				t.Error(err)
				w.WriteHeader(500)
				return
			}
			out.Encode(map[string]any{"ok": true, "access_token": "fixture", "token_type": "Bearer", "id_token": text})
		case "/userinfo":
			if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer fixture" {
				t.Error("unexpected Slack userinfo request")
			}
			out.Encode(map[string]any{"ok": true, "sub": "user-fixture", "name": "Local fixture", "email": "slack-fixture@example.test", "email_verified": true})
		default:
			w.WriteHeader(404)
		}
	}))
	defer provider.Close()
	a := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	if err := a.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer a.ResetBootstrapState()
	users, err := a.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.OAuth2 = core.OAuth2Config{Enabled: true, Providers: []core.OAuth2ProviderConfig{{Name: "slack", ClientId: "client", ClientSecret: "fixture", TokenURL: provider.URL + "/token", UserInfoURL: provider.URL + "/userinfo", Extra: map[string]any{"jwksURL": provider.URL + "/keys"}}}}
	if err := a.Save(users); err != nil {
		t.Fatal(err)
	}
	// Disable auth alert delivery for the fixture; no mail service is used.
	a.OnMailerSend().BindFunc(func(*core.MailerEvent) error { return nil })
	r, err := apis.NewRouter(a)
	if err != nil {
		t.Fatal(err)
	}
	h, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	call := func(method, path, body string) (int, []byte) {
		r, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, raw
	}
	code, raw := call("GET", "/api/collections/users/auth-methods", "")

	var data struct {
		OAuth2 struct {
			Providers []struct{ AuthURL, State, CodeVerifier string }
		}
	}
	if code != 200 || json.Unmarshal(raw, &data) != nil || len(data.OAuth2.Providers) != 1 {
		t.Fatalf("auth methods %d", code)
	}
	p := data.OAuth2.Providers[0]
	target, err := url.Parse(p.AuthURL)
	if err != nil || target.Query().Get("nonce") != p.State || p.State != security.S256Challenge(p.CodeVerifier) {
		t.Fatal("missing verifier-bound nonce")
	}
	post := func(code, verifier string) (int, []byte) {
		body, _ := json.Marshal(map[string]string{"provider": "slack", "code": code, "codeVerifier": verifier, "redirectURL": "https://example.test/callback"})
		return call("POST", "/api/collections/users/auth-with-oauth2", string(body))
	}
	if code, _ := post("fixture", ""); code != 400 {
		t.Fatalf("missing verifier accepted: %d", code)
	}
	if code, _ := post("with-wrong-nonce", p.CodeVerifier); code != 400 {
		t.Fatalf("wrong nonce accepted: %d", code)
	}
	if code, raw := post("fixture", p.CodeVerifier); code != 200 || !strings.Contains(string(raw), "slack-fixture@example.test") {
		t.Fatalf("fixture sign-in failed: %d", code)
	}
	t.Log("Slack: signed local OAuth exchange succeeded; missing verifier and wrong nonce were rejected")
}
