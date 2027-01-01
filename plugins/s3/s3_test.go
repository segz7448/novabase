package s3

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

type fixture struct {
	app        *novabase.NovaBase
	h          http.Handler
	adminToken string
	access     string
	secret     string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	supers, _ := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	su := core.NewRecord(supers)
	su.Set("email", "s3-admin@b.test")
	su.SetPassword("password123456")
	if err := app.Save(su); err != nil {
		t.Fatal(err)
	}
	at, _ := su.NewAuthToken()
	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: r}); err != nil {
		t.Fatal(err)
	}
	h, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{app: app, h: h, adminToken: at}
	// create an access key through the admin API
	body, _ := json.Marshal(map[string]string{"name": "ci"})
	req := httptest.NewRequest("POST", Base+"-admin/keys", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", at)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != 201 {
		t.Fatalf("create key: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Access string `json:"accessKey"`
		Secret string `json:"secretKey"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	f.access, f.secret = out.Access, out.Secret
	return f
}

// signRequest implements Signature Version 4 from the AWS documentation,
// independently of the server's verifier, for test requests.
func (f *fixture) signRequest(t *testing.T, method, target string, payload []byte, extraHeaders map[string]string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, target, bytes.NewReader(payload))
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	date := now.Format("20060102")
	payloadHash := sha256Hex(payload)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	req.Header.Set("Host", "example.com")

	// canonical headers: host;x-amz-content-sha256;x-amz-date
	hdrList := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	values := map[string]string{
		"host":                 "example.com",
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	var ch strings.Builder
	for _, h := range hdrList {
		ch.WriteString(h + ":" + values[h] + "\n")
	}
	// canonical query
	q := req.URL.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var qs []string
	for _, k := range keys {
		for _, v := range q[k] {
			qs = append(qs, uriEncode(k)+"="+uriEncode(v))
		}
	}
	canonical := method + "\n" + req.URL.EscapedPath() + "\n" + strings.Join(qs, "&") + "\n" + ch.String() + "\n" + strings.Join(hdrList, ";") + "\n" + payloadHash
	scope := date + "/us-east-1/s3/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	kDate := hmacSHA256([]byte("AWS4"+f.secret), []byte(date))
	kRegion := hmacSHA256(kDate, []byte("us-east-1"))
	kService := hmacSHA256(kRegion, []byte("s3"))
	kSigning := hmacSHA256(kService, []byte("aws4_request"))
	sig := hex.EncodeToString(hmacSHA256(kSigning, []byte(toSign)))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+f.access+"/"+scope+", SignedHeaders="+strings.Join(hdrList, ";")+", Signature="+sig)
	return req
}

func (f *fixture) s3(t *testing.T, method, target string, payload []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := f.signRequest(t, method, target, payload, headers)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

func TestKeyAdmin(t *testing.T) {
	f := setup(t)
	// list hides the secret
	body, _ := json.Marshal(nil)
	req := httptest.NewRequest("GET", Base+"-admin/keys", nil)
	req.Header.Set("Authorization", f.adminToken)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), f.secret) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), f.access) {
		t.Fatalf("access missing: %s", rec.Body)
	}
	// guests cannot manage keys
	req = httptest.NewRequest("GET", Base+"-admin/keys", nil)
	rec = httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != 401 && rec.Code != 403 {
		t.Fatalf("guest keys: %d", rec.Code)
	}
	_ = body
}

func TestObjectLifecycle(t *testing.T) {
	f := setup(t)
	if rec := f.s3(t, "PUT", Base+"/photos", nil, nil); rec.Code != 200 {
		t.Fatalf("create bucket: %d %s", rec.Code, rec.Body)
	}
	// ListBuckets shows the empty bucket
	rec := f.s3(t, "GET", Base, nil, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<Name>photos</Name>") {
		t.Fatalf("list buckets: %d %s", rec.Code, rec.Body)
	}
	content := []byte("hello s3 from novabase")
	rec = f.s3(t, "PUT", Base+"/photos/cat.jpg", content, map[string]string{"Content-Type": "image/jpeg"})
	if rec.Code != 200 || rec.Header().Get("ETag") == "" {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}
	etag := rec.Header().Get("ETag")
	// get
	rec = f.s3(t, "GET", Base+"/photos/cat.jpg", nil, nil)
	if rec.Code != 200 || rec.Body.String() != string(content) {
		t.Fatalf("get: %d %q", rec.Code, rec.Body)
	}
	if rec.Header().Get("ETag") != etag || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("get headers: %v", rec.Header())
	}
	// head
	rec = f.s3(t, "HEAD", Base+"/photos/cat.jpg", nil, nil)
	if rec.Code != 200 || rec.Header().Get("Content-Length") != fmt.Sprint(len(content)) || rec.Body.Len() != 0 {
		t.Fatalf("head: %d", rec.Code)
	}
	// overwrite
	rec = f.s3(t, "PUT", Base+"/photos/cat.jpg", []byte("v2"), nil)
	if rec.Code != 200 {
		t.Fatalf("overwrite: %d", rec.Code)
	}
	// list objects v2
	rec = f.s3(t, "GET", Base+"/photos?list-type=2&prefix=cat", nil, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<Key>cat.jpg</Key>") || !strings.Contains(rec.Body.String(), "<KeyCount>1</KeyCount>") {
		t.Fatalf("list v2: %d %s", rec.Code, rec.Body)
	}
	// missing key
	rec = f.s3(t, "GET", Base+"/photos/none.jpg", nil, nil)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "NoSuchKey") {
		t.Fatalf("missing: %d", rec.Code)
	}
	// delete object
	rec = f.s3(t, "DELETE", Base+"/photos/cat.jpg", nil, nil)
	if rec.Code != 204 {
		t.Fatalf("delete object: %d", rec.Code)
	}
	// now the bucket deletes
	rec = f.s3(t, "DELETE", Base+"/photos", nil, nil)
	if rec.Code != 204 {
		t.Fatalf("delete bucket: %d", rec.Code)
	}
}

func TestDeleteNonEmptyBucket(t *testing.T) {
	f := setup(t)
	f.s3(t, "PUT", Base+"/bucket-one", nil, nil)
	if rec := f.s3(t, "PUT", Base+"/bucket-one/a.txt", []byte("x"), nil); rec.Code != 200 {
		t.Fatalf("put object: %d", rec.Code)
	}
	rec := f.s3(t, "DELETE", Base+"/bucket-one", nil, nil)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "BucketNotEmpty") {
		t.Fatalf("non-empty delete: %d %s", rec.Code, rec.Body)
	}
}

// tamper always changes the signature. Overwriting the tail with a fixed value
// left one signature in 256 intact, and the request then rightly succeeded.
func tamper(authorization string) string {
	last := "0"
	if strings.HasSuffix(authorization, last) {
		last = "1"
	}
	return authorization[:len(authorization)-1] + last
}

func TestAuthFailures(t *testing.T) {
	f := setup(t)
	// no auth header
	req := httptest.NewRequest("GET", Base, nil)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("unsigned: %d", rec.Code)
	}
	// tampered signature
	req = f.signRequest(t, "GET", Base, nil, nil)
	req.Header.Set("Authorization", tamper(req.Header.Get("Authorization")))
	rec = httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("tampered: %d", rec.Code)
	}
	// unknown access key
	save := f.access
	f.access = "NBUNKNOWN"
	req = f.signRequest(t, "GET", Base, nil, nil)
	rec = httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("unknown key: %d", rec.Code)
	}
	f.access = save
}

func TestMultipart(t *testing.T) {
	f := setup(t)
	f.s3(t, "PUT", Base+"/media", nil, nil)
	// initiate
	rec := f.s3(t, "POST", Base+"/media/big.bin?uploads=", nil, nil)
	if rec.Code != 200 {
		t.Fatalf("initiate: %d %s", rec.Code, rec.Body)
	}
	var init initiateResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &init); err != nil || init.UploadId == "" {
		t.Fatalf("initiate xml: %v %s", err, rec.Body)
	}
	up := url.QueryEscape(init.UploadId)
	// two parts
	part1 := bytes.Repeat([]byte("a"), 5*1024*1024+1)
	part2 := []byte("tail")
	rec = f.s3(t, "PUT", Base+"/media/big.bin?uploadId="+up+"&partNumber=1", part1, nil)
	if rec.Code != 200 || rec.Header().Get("ETag") == "" {
		t.Fatalf("part1: %d", rec.Code)
	}
	etag1 := rec.Header().Get("ETag")
	rec = f.s3(t, "PUT", Base+"/media/big.bin?uploadId="+up+"&partNumber=2", part2, nil)
	etag2 := rec.Header().Get("ETag")
	// complete with the returned etags
	complete := `<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>` + etag1 + `</ETag></Part><Part><PartNumber>2</PartNumber><ETag>` + etag2 + `</ETag></Part></CompleteMultipartUpload>`
	rec = f.s3(t, "POST", Base+"/media/big.bin?uploadId="+up, []byte(complete), map[string]string{"Content-Type": "application/xml"})
	if rec.Code != 200 {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body)
	}
	var done completeResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &done); err != nil || !strings.HasSuffix(strings.Trim(done.ETag, `"`), "-2") {
		t.Fatalf("complete xml: %v %s", err, rec.Body)
	}
	// the assembled object reads back
	rec = f.s3(t, "GET", Base+"/media/big.bin", nil, nil)
	if rec.Code != 200 || rec.Body.Len() != len(part1)+len(part2) {
		t.Fatalf("get assembled: %d len %d", rec.Code, rec.Body.Len())
	}
	got := rec.Body.Bytes()
	if !bytes.Equal(got[:len(part1)], part1) || !bytes.Equal(got[len(part1):], part2) {
		t.Fatal("assembled content mismatch")
	}
	// completing again fails: the upload is gone
	rec = f.s3(t, "POST", Base+"/media/big.bin?uploadId="+up, []byte(complete), map[string]string{"Content-Type": "application/xml"})
	if rec.Code != 404 {
		t.Fatalf("recomplete: %d", rec.Code)
	}
	// abort flow
	rec = f.s3(t, "POST", Base+"/media/other.bin?uploads=", nil, nil)
	var init2 initiateResult
	_ = xml.Unmarshal(rec.Body.Bytes(), &init2)
	rec = f.s3(t, "DELETE", Base+"/media/other.bin?uploadId="+url.QueryEscape(init2.UploadId), nil, nil)
	if rec.Code != 204 {
		t.Fatalf("abort: %d", rec.Code)
	}
}

func TestTraversalRejected(t *testing.T) {
	f := setup(t)
	f.s3(t, "PUT", Base+"/safe", nil, nil)
	rec := f.s3(t, "PUT", Base+"/safe/..%2F..%2Fevil.txt", []byte("x"), nil)
	if rec.Code == 200 {
		t.Fatal("traversal stored")
	}
	rec = f.s3(t, "PUT", Base+"/BadBucket", nil, nil)
	if rec.Code != 400 {
		t.Fatalf("bad bucket: %d", rec.Code)
	}
	_ = io.Discard
}

func TestListPagination(t *testing.T) {
	f := setup(t)
	f.s3(t, "PUT", Base+"/page-bucket", nil, nil)
	for i := 0; i < 5; i++ {
		if rec := f.s3(t, "PUT", fmt.Sprintf("%s/page-bucket/k%d", Base, i), []byte(fmt.Sprint(i)), nil); rec.Code != 200 {
			t.Fatalf("put k%d: %d", i, rec.Code)
		}
	}
	rec := f.s3(t, "GET", Base+"/page-bucket?list-type=2&max-keys=2", nil, nil)
	body := rec.Body.String()
	if !strings.Contains(body, "<IsTruncated>true</IsTruncated>") || !strings.Contains(body, "<NextContinuationToken>k1</NextContinuationToken>") {
		t.Fatalf("page1: %s", body)
	}
	rec = f.s3(t, "GET", Base+"/page-bucket?list-type=2&max-keys=2&continuation-token=k1", nil, nil)
	body = rec.Body.String()
	if !strings.Contains(body, "<Key>k2</Key>") || strings.Contains(body, "<Key>k0</Key>") {
		t.Fatalf("page2: %s", body)
	}
}
