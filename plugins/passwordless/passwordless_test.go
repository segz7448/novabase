package passwordless

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

type smsFixture chan string

func (s smsFixture) Send(_ context.Context, phone, pass string) error {
	s <- phone + ":" + pass
	return nil
}

func TestPasswordlessLocal(t *testing.T) {
	a := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	sms := make(smsFixture, 5)
	cfg := Config{MagicCollection: "users", MagicRedirect: "https://app.example.test/finish", SMSCollection: "users", SMS: sms}
	if err := Register(a, cfg); err != nil {
		t.Fatal(err)
	}
	mail := make(chan string, 5)
	a.OnMailerSend().BindFunc(func(e *core.MailerEvent) error {
		if strings.HasPrefix(e.Message.Subject, "Sign in to ") {
			mail <- e.Message.HTML
		}
		return nil
	})
	if err := a.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.ResetBootstrapState() })
	users, err := a.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	u := core.NewRecord(users)
	u.Set("email", "tester@example.test")
	u.SetVerified(true)
	u.SetRandomPassword()
	if err := a.Save(u); err != nil {
		t.Fatal(err)
	}
	phones, err := a.FindCollectionByNameOrId(PhonesCollection)
	if err != nil {
		t.Fatal(err)
	}
	phone := "+12025550103"
	identity := core.NewRecord(phones)
	identity.Set("phone", phone)
	identity.Set("auth_collection", users.Id)
	identity.Set("account", u.Id)
	if err := a.Save(identity); err != nil {
		t.Fatal(err)
	}
	root, err := apis.NewRouter(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.OnServe().Trigger(&core.ServeEvent{App: a, Router: root}); err != nil {
		t.Fatal(err)
	}
	handler, err := root.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	post := func(path string, body map[string]string) (int, map[string]any) {
		b, _ := json.Marshal(body)
		res, err := srv.Client().Post(srv.URL+"/api/novabase/passwordless/"+path, "application/json", strings.NewReader(string(b)))
		if err != nil {
			t.Error(err)
			return 0, nil
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil {
			t.Error(err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Error(err)
		}
		return res.StatusCode, out
	}

	code, result := post("users/magic/request", map[string]string{"address": u.Email()})
	if code != 200 {
		t.Fatalf("request: %d %v", code, result)
	}
	mailBody := receive(t, mail)
	link := regexp.MustCompile(`href="([^"]+)"`).FindStringSubmatch(mailBody)
	if len(link) != 2 {
		t.Fatal("mail has no clickable link")
	}
	uRL, err := url.Parse(html.UnescapeString(link[1]))
	if err != nil {
		t.Fatal(err)
	}
	fragment, _ := url.ParseQuery(uRL.Fragment)
	if uRL.Host != "app.example.test" || uRL.RawQuery != "" || fragment.Get("challengeId") != result["challengeId"] {
		t.Fatal("bad callback URL")
	}
	payload := map[string]string{"challengeId": fragment.Get("challengeId"), "secret": fragment.Get("secret")}
	codes := make(chan int, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { n, _ := post("users/magic/verify", payload); codes <- n })
	}
	wg.Wait()
	close(codes)
	ok, bad := 0, 0
	for status := range codes {
		if status == 200 {
			ok++
		}
		if status == 400 {
			bad++
		}
	}
	t.Log("Magic link: valid local fixture link, one success across concurrent redemption requests")
	if ok != 1 || bad != 1 {
		t.Fatalf("single-use magic challenge issued %d successes and %d failures", ok, bad)
	}
	code, result = post("users/sms/request", map[string]string{"address": phone})
	if code != 200 {
		t.Fatalf("sms request: %d", code)
	}
	msg := receive(t, (chan string)(sms))
	to, pass, _ := strings.Cut(msg, ":")
	if to != phone || !codePattern.MatchString(pass) {
		t.Fatal("bad SMS fixture")
	}
	wrong := "000000"
	if wrong == pass {
		wrong = "111111"
	}
	for range 5 {
		code, _ = post("users/sms/verify", map[string]string{"challengeId": result["challengeId"].(string), "secret": wrong, "phone": phone})
		if code != 400 {
			t.Fatalf("wrong SMS code: %d", code)
		}
	}
	code, _ = post("users/sms/verify", map[string]string{"challengeId": result["challengeId"].(string), "secret": pass, "phone": phone})
	if code != 400 {
		t.Fatalf("attempt limit: %d", code)
	}
	if _, err := a.DB().NewQuery("UPDATE _nb_login_challenges SET created = 0 WHERE method = 'sms'").Execute(); err != nil {
		t.Fatal(err)
	}
	code, result = post("users/sms/request", map[string]string{"address": phone})
	if code != 200 {
		t.Fatalf("second sms request: %d", code)
	}
	_, pass, _ = strings.Cut(receive(t, (chan string)(sms)), ":")
	payload = map[string]string{"challengeId": result["challengeId"].(string), "secret": pass, "phone": phone}
	code, result = post("users/sms/verify", payload)
	if code != 200 || result["token"] == nil {
		t.Fatalf("paired SMS verification: %d", code)
	}
	code, _ = post("users/sms/verify", payload)
	if code != 400 {
		t.Fatalf("SMS challenge replay returned %d", code)
	}
	code, _ = post("_superusers/sms/request", map[string]string{"address": phone})
	if code != 404 {
		t.Fatalf("superusers were not excluded: %d", code)
	}
	code, _ = post("users/sms/request", map[string]string{"address": "+12025550199"})
	if code != 200 {
		t.Fatalf("unknown account request: %d", code)
	}
	t.Log("SMS: fixture delivery, attempt limit, successful verification, replay rejected, unknown account not sent")
	select {
	case <-sms:
		t.Fatal("unexpected provider call for an unknown account")
	case <-time.After(30 * time.Millisecond):
	}
}

func receive(t *testing.T, ch chan string) string {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(2 * time.Second):
		t.Fatal("fixture timed out")
		return ""
	}
}

func TestTwilioFixture(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/2010-04-01/Accounts/ACTEST/Messages.json" {
			t.Error("unexpected provider endpoint")
		}
		id, auth, ok := r.BasicAuth()
		if !ok || id != "ACTEST" || auth != "fixture" {
			t.Error("missing provider basic auth")
		}
		if err := r.ParseForm(); err != nil || r.Form.Get("To") != "+12025550103" || !strings.Contains(r.Form.Get("Body"), "321987") {
			t.Error("missing provider form content")
		}
		w.WriteHeader(201)
	}))
	defer s.Close()
	p := Twilio{account: "ACTEST", token: "fixture", from: "+12025550102", endpoint: s.URL, client: s.Client()}
	if err := p.Send(context.Background(), "+12025550103", "321987"); err != nil {
		t.Fatal(err)
	}
}
