package apikeys

import (
	"net/http"
	"testing"
	"time"
)

func TestTakeEnforcesLimitAndResets(t *testing.T) {
	p := &plugin{windows: map[string]*window{}}
	for i := 0; i < 3; i++ {
		ok, rem, _ := p.take("k", 3, 50*time.Millisecond)
		if !ok || rem != 2-i {
			t.Fatalf("call %d: ok=%v remaining=%d", i, ok, rem)
		}
	}
	if ok, _, _ := p.take("k", 3, 50*time.Millisecond); ok {
		t.Fatal("4th call must be rejected")
	}
	if ok, _, _ := p.take("other", 3, 50*time.Millisecond); !ok {
		t.Fatal("keys must have independent budgets")
	}
	time.Sleep(60 * time.Millisecond)
	if ok, _, _ := p.take("k", 3, 50*time.Millisecond); !ok {
		t.Fatal("window must reset")
	}
}

func TestExtractKey(t *testing.T) {
	r, _ := http.NewRequest("GET", "/", nil)
	r.Header.Set("X-API-Key", " nbk_a ")
	if extractKey(r) != "nbk_a" {
		t.Fatal("header key")
	}
	r2, _ := http.NewRequest("GET", "/", nil)
	r2.Header.Set("Authorization", "ApiKey nbk_b")
	if extractKey(r2) != "nbk_b" {
		t.Fatal("authorization key")
	}
}

func TestExempt(t *testing.T) {
	if !exempt("/api/health") || !exempt("/api/collections/_superusers/auth-with-password") || exempt("/api/collections/posts/records") {
		t.Fatal("exempt paths wrong")
	}
}
