package connectors

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// Without a server key there are no connector tables, so the newer connectors
// must answer cleanly and never reach a provider.
func TestConnectorsWithoutKeyStayInert(t *testing.T) {
	app, h, admin := bootTest(t, "", func(r *http.Request) (*http.Response, error) {
		t.Fatal("unexpected provider call")
		return nil, nil
	})
	for _, path := range []string{"/payments", "/sender/workflow", "/google-drive/status", "/stripe/status"} {
		httpTest(t, h, "GET", path, admin, "", 503)
	}
	httpTest(t, h, "PUT", "/telegram", admin, `{}`, 503)
	httpTest(t, h, "POST", "/stripe/webhook", "", `{}`, 404)
	if err := SendTelegram(context.Background(), app, "hello"); err != errNotConfigured {
		t.Fatal(err)
	}
	if err := StartSenderWorkflow(context.Background(), app, "a@example.test"); err != errNotConfigured {
		t.Fatal(err)
	}
	if id, sender := ResolveTwilio(app); id != "" || sender != nil {
		t.Fatal("Twilio resolved without a key")
	}
	if _, err := FindPayment(app, "nb"+strings.Repeat("a", 32)); err != errNotConfigured {
		t.Fatal(err)
	}
}
