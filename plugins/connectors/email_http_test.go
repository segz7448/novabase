package connectors

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"testing"

	"github.com/segz7448/novabase/tools/mailer"
)

func TestMailProviderWireContracts(t *testing.T) {
	for _, item := range []struct {
		id, path, header, value, response string
		status                            int
	}{
		{"brevo", "https://api.brevo.com/v3/smtp/email", "Api-Key", "fixture-key", `{"messageId":"accepted"}`, 201},
		{"resend", "https://api.resend.com/emails", "Authorization", "Bearer fixture-key", `{"id":"accepted"}`, 200},
		{"sender", "https://api.sender.net/v2/message/send", "Authorization", "Bearer fixture-key", `{"success":true,"emailId":"accepted"}`, 200},
		{"sendgrid", "https://api.sendgrid.com/v3/mail/send", "Authorization", "Bearer fixture-key", "", 202},
	} {
		t.Run(item.id, func(t *testing.T) {
			seen := 0
			app, h, admin := bootTest(t, strings.Repeat("ab", 32), func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != item.path || r.Method != "POST" || r.Header.Get(item.header) != item.value {
					t.Fatal("provider URL, method or auth header mismatch")
				}
				var b map[string]any
				if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
					t.Fatal(err)
				}
				if b["subject"] == nil {
					t.Fatal("subject not sent")
				}
				switch item.id {
				case "brevo":
					if b["to"].([]any)[0].(map[string]any)["email"] == nil || b["textContent"] == nil {
						t.Fatal("Brevo recipient or content shape")
					}
					if seen == 0 && b["headers"].(map[string]any)["X-Sib-Sandbox"] != "drop" {
						t.Fatal("Brevo sandbox flag missing")
					}
				case "resend":
					if b["to"].([]any)[0] != "receiver@example.test" || b["text"] != "Provider fixture" {
						t.Fatal("Resend recipient or content shape")
					}
				case "sender":
					if b["to"].(map[string]any)["email"] != "receiver@example.test" || b["from"].(map[string]any)["name"] == nil || b["text"] != "Provider fixture" {
						t.Fatal("Sender recipient or content shape")
					}
				case "sendgrid":
					if b["personalizations"].([]any)[0].(map[string]any)["to"] == nil || b["content"].([]any)[0].(map[string]any)["type"] != "text/plain" {
						t.Fatal("SendGrid recipient or content shape")
					}
					if seen == 0 && b["mail_settings"].(map[string]any)["sandbox_mode"].(map[string]any)["enable"] != true {
						t.Fatal("SendGrid sandbox flag missing")
					}
				}
				seen++
				return response(item.status, item.response), nil
			})
			httpTest(t, h, "PUT", "/"+item.id, admin, `{"key":"fixture-key"}`, 204)
			sandbox := item.id == "brevo" || item.id == "sendgrid"
			if sandbox {
				if got := httpTest(t, h, "POST", "/"+item.id+"/test", admin, "", 200); !strings.Contains(got, `"delivered":false`) {
					t.Fatal(got)
				}
			}
			httpTest(t, h, "POST", "/"+item.id+"/activate", admin, "", 204)
			err := app.NewMailClient().Send(&mailer.Message{From: mail.Address{Address: "sender@example.test"}, To: []mail.Address{{Address: "receiver@example.test"}}, Subject: "Provider fixture", Text: "Provider fixture"})
			if err != nil {
				t.Fatal(err)
			}
			expected := 1
			if sandbox {
				expected++
			}
			if seen != expected {
				t.Fatalf("requests: %v", seen)
			}
		})
	}
}

func TestTwilioOfficialTestCredentialContract(t *testing.T) {
	sid := "AC" + strings.Repeat("a", 32)
	app, h, admin := bootTest(t, strings.Repeat("ab", 32), func(r *http.Request) (*http.Response, error) {
		user, pass, ok := r.BasicAuth()
		if !ok || r.URL.String() != "https://api.twilio.com/2010-04-01/Accounts/"+sid+"/Messages.json" || user != sid || pass != "twilio-fixture-token" {
			t.Fatal("Twilio endpoint or Basic Auth mismatch")
		}
		if err := r.ParseForm(); err != nil || r.Form.Get("From") != twilioMagicFrom || r.Form.Get("To") != "+12025550123" || r.Form.Get("Body") == "" {
			t.Fatal("Twilio form did not match test credentials request")
		}
		return response(201, `{"sid":"SM0001","status":"queued"}`), nil
	})
	blob := fmt.Sprintf(`{"sid":%q,"token":"twilio-fixture-token","from":%q}`, sid, twilioMagicFrom)
	httpTest(t, h, "PUT", "/twilio", admin, blob, 204)
	if id, sender := ResolveTwilio(app); id != "" || sender != nil {
		t.Fatal("Twilio test configuration enabled sign-in delivery")
	}
	httpTest(t, h, "POST", "/twilio/test", admin, "", 200)
	httpTest(t, h, "DELETE", "/twilio", admin, "", 204)
	httpTest(t, h, "POST", "/twilio/test", admin, "", 404)
}

func TestResendWireContract(t *testing.T) {
	seen := 0
	app, h, admin := bootTest(t, strings.Repeat("ab", 32), func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://api.resend.com/emails" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Fatal("provider URL, method or auth header mismatch")
		}
		var b map[string]any
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			t.Fatal(err)
		}
		// Resend rejects "<user@host>", so unnamed addresses go out plain.
		if b["to"].([]any)[0] != "receiver@example.test" || b["from"] != "sender@example.test" {
			t.Fatal("Resend address shape", b["from"], b["to"])
		}
		if b["cc"].([]any)[0] != `"Copy" <copy@example.test>` || b["reply_to"].([]any)[0] != "reply@example.test" {
			t.Fatal("Resend cc or reply-to shape", b["cc"], b["reply_to"])
		}
		if b["subject"] != "Provider fixture" || b["text"] != "Provider fixture" {
			t.Fatal("Resend content shape")
		}
		seen++
		return response(200, `{"id":"accepted"}`), nil
	})
	httpTest(t, h, "PUT", "/resend", admin, `{"key":"fixture-key"}`, 204)
	httpTest(t, h, "POST", "/resend/activate", admin, "", 204)
	err := app.NewMailClient().Send(&mailer.Message{
		From:    mail.Address{Address: "sender@example.test"},
		To:      []mail.Address{{Address: "receiver@example.test"}},
		Cc:      []mail.Address{{Name: "Copy", Address: "copy@example.test"}},
		Headers: map[string]string{"Reply-To": "reply@example.test"},
		Subject: "Provider fixture", Text: "Provider fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen != 1 {
		t.Fatalf("requests: %v", seen)
	}
}

func TestSenderWorkflowNeedsConfirmation(t *testing.T) {
	sent := 0
	_, h, admin := bootTest(t, strings.Repeat("ab", 32), func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://api.sender.net/v2/workflows/approved-workflow/start" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Fatal("wrong workflow endpoint or auth")
		}
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["email"] != "contact@example.test" {
			t.Fatal("wrong workflow contact")
		}
		sent++
		return response(http.StatusOK, `{"success":true}`), nil
	})
	httpTest(t, h, "PUT", "/sender", admin, `{"key":"fixture-key","workflowId":"approved-workflow"}`, 204)
	httpTest(t, h, "POST", "/sender/workflow", admin, `{"email":"contact@example.test"}`, 400)
	httpTest(t, h, "POST", "/sender/workflow", admin, `{"email":"contact@example.test","confirm":true}`, 200)
	if sent != 1 {
		t.Fatal("workflow send count")
	}
}
