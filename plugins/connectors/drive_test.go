package connectors

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDriveDeviceFlowAndBackupCopyContract(t *testing.T) {
	var size int64
	sent := false
	app, h, admin := bootTest(t, strings.Repeat("ab", 32), func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.String() == "https://oauth2.googleapis.com/device/code":
			if r.ParseForm() != nil || r.Form.Get("scope") != driveScope {
				t.Fatal("wrong OAuth scope")
			}
			return response(200, `{"device_code":"device-fixture","user_code":"TEST-QA42","verification_url":"https://www.google.com/device","interval":5,"expires_in":1800}`), nil
		case r.URL.String() == googleToken:
			if r.ParseForm() != nil || r.Form.Get("client_secret") != "fixture-oauth-secret" {
				t.Fatal("OAuth client info missing")
			}
			if r.Form.Get("grant_type") == "refresh_token" {
				if r.Form.Get("refresh_token") != "fixture-refresh" {
					t.Fatal("wrong refresh grant")
				}
				return response(200, `{"access_token":"fixture-access"}`), nil
			}
			if r.Form.Get("device_code") != "device-fixture" {
				t.Fatal("wrong device code")
			}
			return response(200, `{"access_token":"fixture-access","refresh_token":"fixture-refresh","scope":"https://www.googleapis.com/auth/drive.file"}`), nil
		case r.URL.String() == driveUpload && r.Method == "POST":
			if r.Header.Get("Authorization") != "Bearer fixture-access" {
				t.Fatal("missing grant")
			}
			size, _ = strconv.ParseInt(r.Header.Get("X-Upload-Content-Length"), 10, 64)
			res := response(200, "")
			res.Header.Set("Location", "https://www.googleapis.com/upload/drive/v3/files?uploadType=resumable&upload_id=fixture")
			return res, nil
		case r.URL.Host == "www.googleapis.com" && r.URL.Query().Get("upload_id") == "fixture" && r.Method == "PUT":
			raw, err := io.ReadAll(r.Body)
			if err != nil || int64(len(raw)) != size || r.ContentLength != size || r.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-%d/%d", size-1, size) {
				t.Fatal("incorrect uploaded bytes")
			}
			zr, err := zip.NewReader(bytes.NewReader(raw), size)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, f := range zr.File {
				if f.Name == "data.db" {
					found = true
				}
			}
			if !found {
				t.Fatal("archive has no database")
			}
			sent = true
			return response(200, fmt.Sprintf(`{"id":"file-fixture","size":%q,"sha256Checksum":%q}`, strconv.FormatInt(size, 10), fmt.Sprintf("%x", sha256.Sum256(raw)))), nil
		default:
			t.Fatalf("unexpected Google request: %s", r.URL.Host)
			return nil, nil
		}
	})
	start := httpTest(t, h, "POST", "/google-drive/start", admin, `{"clientId":"qa.apps.googleusercontent.com","clientSecret":"fixture-oauth-secret"}`, 200)
	if !strings.Contains(start, "TEST-QA42") || strings.Contains(start, "device-fixture") || strings.Contains(start, "fixture-oauth-secret") {
		t.Fatal("leaked OAuth secret or code missing")
	}
	httpTest(t, h, "POST", "/google-drive/poll", admin, "", 200)
	app.Store().Get(storeKey).(*service).drive.pending.next = time.Now().Add(-time.Second)
	out := httpTest(t, h, "POST", "/google-drive/poll", admin, "", 200)
	if !strings.Contains(out, `"state":"connected"`) {
		t.Fatal(out)
	}
	if err := app.CreateBackup(context.Background(), "qa.zip"); err != nil {
		t.Fatal(err)
	}
	if status := httpTest(t, h, "GET", "/google-drive/status", admin, "", 200); !sent || !strings.Contains(status, "copied") {
		t.Fatal("copy did not finish: " + status)
	}
	httpTest(t, h, "DELETE", "/google-drive", admin, "", 204)
}
