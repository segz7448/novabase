package functions

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type testHTTPFunc func(*http.Request) (*http.Response, error)

func (f testHTTPFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEgressPolicyAtTransport(t *testing.T) {
	cases := []struct {
		name            string
		allowed         []string
		start, redirect string
		wantError       bool
		wantCalls       int
	}{
		{"denied initial destination", []string{"allow.example.test"}, "https://other.example.test/", "", true, 0},
		{"allowlist does not approve redirected destination", []string{"allow.example.test"}, "https://allow.example.test/", "https://other.example.test/", true, 1},
		{"same origin redirect", []string{"allow.example.test"}, "https://allow.example.test/", "/done", false, 2},
		{"cross origin redirect does not forward data", []string{"*.example.test"}, "https://allow.example.test/", "https://other.example.test/", true, 1},
		{"transport downgrade refused", []string{"allow.example.test"}, "https://allow.example.test/", "http://allow.example.test/", true, 1},
		{"empty policy permits nothing", []string{}, "https://allow.example.test/", "", true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			base := testHTTPFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				res := &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("fixture")), Request: req}
				if calls == 1 && tc.redirect != "" {
					res.StatusCode = 307
					res.Header.Set("Location", tc.redirect)
				}
				return res, nil
			})
			res, err := egressClient(tc.allowed, base).Get(tc.start)
			if err == nil {
				res.Body.Close()
			}
			if (err != nil) != tc.wantError || calls != tc.wantCalls {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}
