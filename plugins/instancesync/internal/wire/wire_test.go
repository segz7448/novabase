package wire

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/segz7448/novabase/plugins/instancesync/internal/pair"
)

func TestTLSWireCredentialReplayAndFixedOrigin(t *testing.T) {
	valid := func() string { return strings.Repeat("h", 43) }
	w := pair.Window{Sender: "replica-instance-1", Epoch: "replica-incarnation-1", After: 10, Head: 20}
	calls := 0
	r := Receiver{Sender: w.Sender, Epoch: w.Epoch, Secret: valid, Apply: func(_ context.Context, p pair.Window) (bool, error) {
		calls++
		if p.Head != w.Head {
			t.Error("wrong window")
		}
		return calls > 1, nil
	}}
	server := httptest.NewTLSServer(r)
	t.Cleanup(server.Close)
	sender, err := NewSender(server.URL, valid, server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []bool{false, true} {
		ack, err := sender.Deliver(context.Background(), w)
		if err != nil || ack.Replayed != expected {
			t.Fatal(ack, err)
		}
	}
	wrong, err := NewSender(server.URL, func() string { return strings.Repeat("x", 43) }, server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrong.Deliver(context.Background(), w); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatal(err)
	}
	w.Epoch = "wrong"
	if _, err := sender.Deliver(context.Background(), w); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatal(err)
	}
	if _, err := NewSender(strings.Replace(server.URL, "https:", "http:", 1), valid, server.Client().Transport); err == nil {
		t.Fatal("insecure URL accepted")
	}
	if calls != 2 {
		t.Fatal("rejected calls reached apply", calls)
	}
}

func TestSenderDoesNotFollowRedirectOrAcceptMismatchedAck(t *testing.T) {
	called := 0
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called++ }))
	t.Cleanup(target.Close)
	redirect := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	secret := func() string { return strings.Repeat("h", 43) }
	s, err := NewSender(redirect.URL, secret, redirect.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deliver(context.Background(), pair.Window{Head: 1}); err == nil || !strings.Contains(err.Error(), "307") || called != 0 {
		t.Fatal(err, called)
	}
	forged := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", media)
		_, _ = io.WriteString(w, `{"head":2,"sender":"","epoch":"","replayed":false}`)
	}))
	t.Cleanup(forged.Close)
	s, err = NewSender(forged.URL, secret, forged.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deliver(context.Background(), pair.Window{Head: 1}); err == nil {
		t.Fatal("wrong ack advanced receipt")
	}
}
