package apis

import (
	"net/http"
	"strings"
)

func setPrivateDownloadHeaders(h http.Header) {
	h.Set("Cache-Control", "private, no-store")
	h.Set("Referrer-Policy", "no-referrer")
}

// A redirect happens before the download handler can inspect a file field. Treat
// download paths with a token as sensitive without changing the redirect target.
func setPrivateDownloadRedirectHeaders(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return
	}
	path := req.URL.Path
	if (strings.HasPrefix(path, "/api/files/") || strings.HasPrefix(path, "/api/backups/")) && req.URL.Query().Has("token") {
		setPrivateDownloadHeaders(w.Header())
	}
}

func privateDownloadRedirect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		setPrivateDownloadRedirectHeaders(w, req)
		next.ServeHTTP(w, req)
	})
}

// http.ServeContent drops Cache-Control on errors such as an invalid Range.
// Reapply the private policy at commit time for every download response.
type privateDownloadResponseWriter struct {
	http.ResponseWriter
}

func (w privateDownloadResponseWriter) WriteHeader(status int) {
	setPrivateDownloadHeaders(w.Header())
	w.ResponseWriter.WriteHeader(status)
}
