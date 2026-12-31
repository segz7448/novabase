package connectors

import (
	"encoding/json"
	"net/http"
	"net/mail"
	"strings"
	"testing"

	"github.com/segz7448/novabase/tools/mailer"
)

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
