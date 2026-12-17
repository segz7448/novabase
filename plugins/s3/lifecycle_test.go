package s3

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
)

func (f *fixture) lifecycle(method, endpoint, body string, auth bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, lifecycleBase+endpoint, bytes.NewBufferString(body))
	if auth {
		req.Header.Set("Authorization", f.adminToken)
	}
	req.Header.Set("Content-Type", "application/json")
	r := httptest.NewRecorder()
	f.h.ServeHTTP(r, req)
	return r
}

func mustStatus(t *testing.T, res *httptest.ResponseRecorder, status int) {
	t.Helper()
	if res.Code != status {
		t.Fatalf("HTTP %d, want %d: %s", res.Code, status, res.Body.String())
	}
}

func readLifecycleReport(t *testing.T, r *httptest.ResponseRecorder) lifecycleReport {
	t.Helper()
	mustStatus(t, r, 200)
	var result lifecycleReport
	if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestLifecycleCleanupScopesAndPreservesActiveWrites(t *testing.T) {
	f := setup(t)
	for _, p := range []string{"logs-retained/a%25/old", "logs-retained/a%25/fresh", "logs-retained/aX/old", "logs-retained/A%25/old", "logs-other/a%25/old"} {
		mustStatus(t, f.s3(t, "PUT", Base+"/"+p, []byte("indexed data"), nil), 200)
	}
	past := time.Now().Add(-72 * time.Hour).UnixMilli()
	if _, err := f.app.DB().NewQuery(`UPDATE _nb_s3_objects SET modified={:past} WHERE key LIKE '%old'`).Bind(dbx.Params{"past": past}).Execute(); err != nil {
		t.Fatal(err)
	}
	makeUpload := func(key string) string {
		r := f.s3(t, "POST", Base+"/logs-retained/"+key+"?uploads", nil, nil)
		mustStatus(t, r, 200)
		var init initiateResult
		if err := xml.Unmarshal(r.Body.Bytes(), &init); err != nil || init.UploadId == "" {
			t.Fatalf("init: %v %s", err, r.Body)
		}
		return init.UploadId
	}
	old, active, empty := makeUpload("a%25/abandoned"), makeUpload("a%25/active"), makeUpload("a%25/empty")
	for _, r := range []struct{ key, id string }{{"abandoned", old}, {"active", active}} {
		mustStatus(t, f.s3(t, "PUT", fmt.Sprintf("%s/logs-retained/a%%25/%s?uploadId=%s&partNumber=1", Base, r.key, r.id), []byte("part"), nil), 200)
	}
	if _, err := f.app.DB().NewQuery(`UPDATE _nb_s3_parts SET created={:past} WHERE part=0 OR upload={:abandoned}`).Bind(dbx.Params{"past": past, "abandoned": old}).Execute(); err != nil {
		t.Fatal(err)
	}
	inactive := `{"bucket":"logs-retained","prefix":"a%/","expireDays":1,"inactiveDays":2,"enabled":false}`
	mustStatus(t, f.lifecycle("GET", "/rules", "", false), 401)
	mustStatus(t, f.lifecycle("PUT", "/rules", `{"bucket":"..","expireDays":1}`, true), 400)
	mustStatus(t, f.lifecycle("PUT", "/rules", inactive, true), 200)
	for _, r := range []*httptest.ResponseRecorder{f.lifecycle("GET", "/preview", "", true), f.lifecycle("POST", "/sweep", `{"confirm":true}`, true)} {
		if out := readLifecycleReport(t, r); out != (lifecycleReport{}) {
			t.Fatalf("inactive rule: %+v", out)
		}
	}
	if out := readLifecycleReport(t, f.lifecycle("POST", "/preview", inactive, true)); out != (lifecycleReport{Objects: 1, Uploads: 2}) {
		t.Fatalf("proposal: %+v", out)
	}
	mustStatus(t, f.s3(t, "GET", Base+"/logs-retained/a%25/old", nil, nil), 200)
	enabled := `{"bucket":"logs-retained","prefix":"a%/","expireDays":1,"inactiveDays":2,"enabled":true}`
	mustStatus(t, f.lifecycle("PUT", "/rules", enabled, true), 200)
	mustStatus(t, f.lifecycle("POST", "/sweep", `{"confirm":false}`, true), 400)
	if out := readLifecycleReport(t, f.lifecycle("POST", "/sweep", `{"confirm":true}`, true)); out != (lifecycleReport{Objects: 1, Uploads: 2}) {
		t.Fatalf("real cleanup: %+v", out)
	}
	mustStatus(t, f.s3(t, "GET", Base+"/logs-retained/a%25/old", nil, nil), 404)
	for _, p := range []string{"logs-retained/a%25/fresh", "logs-retained/aX/old", "logs-retained/A%25/old", "logs-other/a%25/old"} {
		mustStatus(t, f.s3(t, "GET", Base+"/"+p, nil, nil), 200)
	}
	if _, err := os.Stat(filepath.Join(dataRoot(f.app), "objects", "logs-retained", "a%", "old")); !os.IsNotExist(err) {
		t.Fatalf("object on disk: %v", err)
	}
	for _, id := range []string{old, empty} {
		if _, err := os.Stat(partDir(f.app, id)); !os.IsNotExist(err) {
			t.Fatalf("abandoned temp on disk: %v", err)
		}
	}
	mustStatus(t, f.s3(t, "DELETE", Base+"/logs-retained/a%25/abandoned?uploadId="+old, nil, nil), 404)
	mustStatus(t, f.s3(t, "DELETE", Base+"/logs-retained/a%25/active?uploadId="+active, nil, nil), 204)
	if out := readLifecycleReport(t, f.lifecycle("POST", "/sweep", `{"confirm":true}`, true)); out != (lifecycleReport{}) {
		t.Fatalf("idempotence: %+v", out)
	}
	mustStatus(t, f.lifecycle("DELETE", "/rules/1", "", true), 204)
}

func TestLifecycleDoesNotDeleteBytesForLegacyAliasedKey(t *testing.T) {
	f := setup(t)
	mustStatus(t, f.s3(t, "PUT", Base+"/old-bucket/path/object", []byte("keep"), nil), 200)
	past := time.Now().Add(-48 * time.Hour).UnixMilli()
	if _, err := f.app.DB().NewQuery(`UPDATE _nb_s3_objects SET modified={:past}`).Bind(dbx.Params{"past": past}).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.DB().NewQuery(`INSERT INTO _nb_s3_objects VALUES ('old-bucket','path//object',4,'same','',{:now})`).Bind(dbx.Params{"now": time.Now().UnixMilli()}).Execute(); err != nil {
		t.Fatal(err)
	}
	mustStatus(t, f.lifecycle("PUT", "/rules", `{"bucket":"old-bucket","expireDays":1,"enabled":true}`, true), 200)
	if out := readLifecycleReport(t, f.lifecycle("POST", "/sweep", `{"confirm":true}`, true)); out != (lifecycleReport{Failed: 1}) {
		t.Fatalf("legacy alias: %+v", out)
	}
	mustStatus(t, f.s3(t, "GET", Base+"/old-bucket/path/object", nil, nil), 200)
}

func TestLifecycleAdvancesPastAnUnremovableBatch(t *testing.T) {
	f := setup(t)
	mustStatus(t, f.s3(t, "PUT", Base+"/batch-bucket/removable", []byte("remove this"), nil), 200)
	fresh := time.Now().Add(-36 * time.Hour).UnixMilli()
	if _, err := f.app.DB().NewQuery(`UPDATE _nb_s3_objects SET modified={:stamp}`).Bind(dbx.Params{"stamp": fresh}).Execute(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < lifecycleBatch; i++ {
		if _, err := f.app.DB().NewQuery(`INSERT INTO _nb_s3_objects VALUES ('batch-bucket',{:key},4,'test','',{:stamp})`).Bind(dbx.Params{"key": fmt.Sprintf("unsafe//%d", i), "stamp": fresh - 1}).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	mustStatus(t, f.lifecycle("PUT", "/rules", `{"bucket":"batch-bucket","expireDays":1,"enabled":true}`, true), 200)
	if got := readLifecycleReport(t, f.lifecycle("POST", "/sweep", `{"confirm":true}`, true)); got != (lifecycleReport{Failed: lifecycleBatch, More: true}) {
		t.Fatalf("first batch: %+v", got)
	}
	if got := readLifecycleReport(t, f.lifecycle("POST", "/sweep", `{"confirm":true}`, true)); got != (lifecycleReport{Objects: 1}) {
		t.Fatalf("second batch: %+v", got)
	}
	mustStatus(t, f.s3(t, "GET", Base+"/batch-bucket/removable", nil, nil), 404)
}
