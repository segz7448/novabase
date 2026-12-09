package authguard

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestKind(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/collections/users/auth-with-password", nil)
	if kind(r) != "login" {
		t.Fatal("login kind")
	}
	r = httptest.NewRequest(http.MethodPost, "/api/collections/users/request-password-reset", nil)
	if kind(r) != "mail" {
		t.Fatal("mail kind")
	}
	r = httptest.NewRequest(http.MethodGet, "/api/collections/users/records", nil)
	if kind(r) != "" {
		t.Fatal("none kind")
	}
}

func TestPrune(t *testing.T) {
	now := time.Now()
	ts := []time.Time{now.Add(-2 * time.Minute), now.Add(-10 * time.Second)}
	if len(prune(ts, now, time.Minute)) != 1 {
		t.Fatal("prune")
	}
}
