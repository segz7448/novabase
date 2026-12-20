package apis

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/segz7448/novabase/core"
	"golang.org/x/crypto/acme/autocert"
)

func TestPrivateDownloadRedirectHeaders(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		method string
		path   string
		query  string
		priv   bool
	}{
		{"file", http.MethodGet, "/api/files/fixture/record/image.png", "?token=fixture-marker&thumb=100x100", true},
		{"backup head", http.MethodHead, "/api/backups/fixture.zip", "?%74oken=fixture-marker", true},
		{"public file", http.MethodGet, "/api/files/fixture/record/public.png", "?thumb=100x100", false},
		{"other route", http.MethodGet, "/api/health", "?token=fixture-marker", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, useTLS := range []bool{true, false} {
				scheme := "http"
				if useTLS {
					scheme = "https"
				}
				req := httptest.NewRequest(tc.method, scheme+"://www.example.invalid"+tc.path+tc.query, nil)
				req.RequestURI = req.URL.RequestURI()
				res := httptest.NewRecorder()
				var wantCode int
				wantHost := "example.invalid"
				if useTLS {
					event := &core.RequestEvent{}
					event.Response, event.Request = res, req
					if err := wwwRedirect([]string{"www.example.invalid"}).Func(event); err != nil {
						t.Fatal(err)
					}
					wantCode = http.StatusTemporaryRedirect
				} else {
					privateDownloadRedirect(new(autocert.Manager).HTTPHandler(nil)).ServeHTTP(res, req)
					wantCode = http.StatusFound
					wantHost = "www.example.invalid"
				}
				if res.Code != wantCode {
					t.Fatalf("redirect status %d, want %d", res.Code, wantCode)
				}
				loc, err := url.Parse(res.Header().Get("Location"))
				if err != nil || loc.Scheme != "https" || loc.Host != wantHost || loc.Path != req.URL.Path || loc.RawQuery != req.URL.RawQuery {
					t.Fatal("redirect did not retain the expected canonical target and query")
				}
				cache, ref := res.Header().Get("Cache-Control"), res.Header().Get("Referrer-Policy")
				if tc.priv && (cache != "private, no-store" || ref != "no-referrer") {
					t.Fatal("signed download redirect may be cached or referred")
				}
				if !tc.priv && (cache != "" || ref != "") {
					t.Fatal("unrelated redirect policy changed")
				}
			}
		})
	}
}
