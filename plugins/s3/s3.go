// Package s3 serves an S3-compatible API (Signature Version 4) backed by the
// local data directory, so standard S3 tools (AWS CLI, rclone, every S3 SDK)
// can use NovaBase as their object store with no external storage account.
// Objects live under pb_data/s3 and are covered by ordinary backups.
package s3

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

// Base is the URL prefix of the S3 endpoint.
const Base = "/api/novabase/s3"

const (
	keysTable    = "_nb_s3_keys"
	objectsTable = "_nb_s3_objects"
	partsTable   = "_nb_s3_parts"
)

var (
	bucketShape = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	errInput    = errors.New("invalid request")
)

// Register binds the tables and the S3 endpoint. Every request under Base is
// authenticated with Signature Version 4 against keys created in Studio or
// the admin API.
func Register(app core.App) {
	lifecycle := newLifecycle(app)
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_s3_keys (
   id TEXT PRIMARY KEY,name TEXT NOT NULL,access TEXT UNIQUE NOT NULL,secret TEXT NOT NULL,
   created INTEGER NOT NULL);
   CREATE TABLE IF NOT EXISTS _nb_s3_objects (
   bucket TEXT NOT NULL,key TEXT NOT NULL,size INTEGER NOT NULL,etag TEXT NOT NULL,
   content_type TEXT NOT NULL DEFAULT '',modified INTEGER NOT NULL,PRIMARY KEY(bucket,key));
   CREATE TABLE IF NOT EXISTS _nb_s3_buckets (
   name TEXT PRIMARY KEY,created INTEGER NOT NULL);
   CREATE TABLE IF NOT EXISTS _nb_s3_parts (
   upload TEXT NOT NULL,bucket TEXT NOT NULL,key TEXT NOT NULL,part INTEGER NOT NULL,
   size INTEGER NOT NULL,etag TEXT NOT NULL,created INTEGER NOT NULL,PRIMARY KEY(upload,part));`).Execute()
		if err != nil {
			return err
		}
		return lifecycle.bootstrap()
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		// admin API (superuser): manage access keys and browse buckets
		e.Router.POST(Base+"-admin/keys", createKey).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		e.Router.GET(Base+"-admin/keys", listKeys).Bind(apis.RequireSuperuserAuth())
		e.Router.DELETE(Base+"-admin/keys/{id}", deleteKey).Bind(apis.RequireSuperuserAuth())
		e.Router.GET(Base+"-admin/buckets", listBucketsAdmin).Bind(apis.RequireSuperuserAuth())
		lifecycle.routes(e)
		// the S3 endpoint itself: SigV4 checked inside. Register explicit
		// methods: an Any wildcard would conflict with the static file
		// catch-all that main.go registers at GET /{path...}.
		e.Router.GET(Base+"/{path...}", serveS3(app, lifecycle))
		e.Router.PUT(Base+"/{path...}", serveS3(app, lifecycle))
		e.Router.POST(Base+"/{path...}", serveS3(app, lifecycle))
		e.Router.DELETE(Base+"/{path...}", serveS3(app, lifecycle))
		e.Router.GET(Base, serveS3(app, lifecycle))
		e.Router.PUT(Base, serveS3(app, lifecycle))
		e.Router.POST(Base, serveS3(app, lifecycle))
		e.Router.DELETE(Base, serveS3(app, lifecycle))
		return e.Next()
	})
	lifecycle.wake = core.QuietDataCron(app, false, "novabase-s3-lifecycle", "*/10 * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_s3_lifecycle WHERE enabled=1)`, lifecycle.scheduledSweep)
}

// ---- admin API -----------------------------------------------------------

type accessKey struct {
	ID      string `db:"id" json:"id"`
	Name    string `db:"name" json:"name"`
	Access  string `db:"access" json:"access"`
	Secret  string `db:"secret" json:"-"`
	Created int64  `db:"created" json:"createdMs"`
}

func createKey(e *core.RequestEvent) error {
	var in struct {
		Name string `json:"name"`
	}
	if e.BindBody(&in) != nil {
		return e.BadRequestError("Pass a key name.", nil)
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 80 {
		return e.BadRequestError("Pass a key name.", nil)
	}
	var idRaw, accessRaw, secretRaw [16]byte
	if _, err := rand.Read(idRaw[:]); err != nil {
		return e.InternalServerError("Could not create the key.", nil)
	}
	if _, err := rand.Read(accessRaw[:]); err != nil {
		return e.InternalServerError("Could not create the key.", nil)
	}
	if _, err := rand.Read(secretRaw[:]); err != nil {
		return e.InternalServerError("Could not create the key.", nil)
	}
	id := hex.EncodeToString(idRaw[:8])
	access := "NB" + strings.ToUpper(hex.EncodeToString(accessRaw[:8]))
	secret := hex.EncodeToString(secretRaw[:])
	p := dbx.Params{"id": id, "name": in.Name, "access": access, "secret": secret, "now": time.Now().UnixMilli()}
	if _, err := e.App.DB().NewQuery("INSERT INTO " + keysTable + "(id,name,access,secret,created) VALUES({:id},{:name},{:access},{:secret},{:now})").Bind(p).Execute(); err != nil {
		return e.InternalServerError("Could not create the key.", nil)
	}
	// the secret is returned exactly once, here
	return e.JSON(http.StatusCreated, map[string]any{"id": id, "name": in.Name, "accessKey": access, "secretKey": secret})
}

func listKeys(e *core.RequestEvent) error {
	rows := []accessKey{}
	if err := e.App.DB().NewQuery("SELECT id,name,access,secret,created FROM " + keysTable + " ORDER BY created DESC").All(&rows); err != nil {
		return e.InternalServerError("Could not list keys.", nil)
	}
	return e.JSON(200, map[string]any{"items": rows})
}

func deleteKey(e *core.RequestEvent) error {
	id := e.Request.PathValue("id")
	result, err := e.App.DB().NewQuery("DELETE FROM " + keysTable + " WHERE id={:id}").Bind(dbx.Params{"id": id}).Execute()
	if err != nil {
		return e.InternalServerError("Could not delete the key.", nil)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return e.NotFoundError("Key not found.", nil)
	}
	return e.NoContent(http.StatusNoContent)
}

func listBucketsAdmin(e *core.RequestEvent) error {
	type bucket struct {
		Name    string `db:"bucket" json:"name"`
		Objects int    `db:"n" json:"objects"`
		Bytes   int64  `db:"size" json:"bytes"`
	}
	rows := []bucket{}
	if err := e.App.DB().NewQuery("SELECT bucket, count(*) AS n, COALESCE(sum(size),0) AS size FROM " + objectsTable + " GROUP BY bucket ORDER BY bucket").All(&rows); err != nil {
		return e.InternalServerError("Could not list buckets.", nil)
	}
	return e.JSON(200, map[string]any{"items": rows})
}

// ---- SigV4 ---------------------------------------------------------------

func hmacSHA256(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

var errAuth = errors.New("signature mismatch")

// verifySigV4 checks the Authorization header form of Signature Version 4
// and returns the access key used. The request body must already be hashed
// by the caller for the canonical request; payloadHash is the value of the
// x-amz-content-sha256 header (may be UNSIGNED-PAYLOAD).
func verifySigV4(app core.App, r *http.Request, payloadHash string) (string, error) {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
		return "", errAuth
	}
	fields := map[string]string{}
	for _, part := range strings.Split(strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 "), ", ") {
		k, v, ok := strings.Cut(part, "=")
		if ok {
			fields[k] = v
		}
	}
	cred := strings.Split(fields["Credential"], "/")
	if len(cred) != 5 || cred[3] != "s3" || cred[4] != "aws4_request" {
		return "", errAuth
	}
	access, date, region := cred[0], cred[1], cred[2]
	signed := strings.Split(fields["SignedHeaders"], ";")
	if fields["Signature"] == "" || len(signed) == 0 {
		return "", errAuth
	}
	var key accessKey
	if err := app.DB().NewQuery("SELECT id,name,access,secret,created FROM " + keysTable + " WHERE access={:access}").Bind(dbx.Params{"access": access}).One(&key); err != nil {
		return "", errAuth
	}

	// canonical request
	var hdrs strings.Builder
	lower := map[string]string{}
	for k, v := range r.Header {
		lower[strings.ToLower(k)] = strings.Join(v, ",")
	}
	lower["host"] = r.Host
	for _, h := range signed {
		h = strings.TrimSpace(h)
		hdrs.WriteString(h)
		hdrs.WriteString(":")
		hdrs.WriteString(strings.Join(strings.Fields(lower[h]), " "))
		hdrs.WriteString("\n")
	}
	canonical := strings.Join([]string{
		r.Method,
		escapePath(r.URL.EscapedPath()),
		canonicalQuery(r),
		hdrs.String(),
		strings.Join(signed, ";"),
		payloadHash,
	}, "\n")
	amzDate := r.Header.Get("X-Amz-Date")
	if amzDate == "" {
		return "", errAuth
	}
	scope := date + "/" + region + "/s3/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	kDate := hmacSHA256([]byte("AWS4"+key.Secret), []byte(date))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte("s3"))
	kSigning := hmacSHA256(kService, []byte("aws4_request"))
	want := hex.EncodeToString(hmacSHA256(kSigning, []byte(toSign)))
	if subtle.ConstantTimeCompare([]byte(want), []byte(fields["Signature"])) != 1 {
		return "", errAuth
	}
	// reject requests older than 15 minutes
	if t, err := time.Parse("20060102T150405Z", amzDate); err != nil || time.Since(t) > 15*time.Minute || time.Until(t) > 15*time.Minute {
		return "", errAuth
	}
	return access, nil
}

func escapePath(p string) string {
	// S3 signs the URI-encoded path without encoding the slashes
	if p == "" {
		return "/"
	}
	return p
}

func canonicalQuery(r *http.Request) string {
	q := r.URL.Query()
	delete(q, "X-Amz-Signature")
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vals := q[k]
		sort.Strings(vals)
		for _, v := range vals {
			parts = append(parts, uriEncode(k)+"="+uriEncode(v))
		}
	}
	return strings.Join(parts, "&")
}

func uriEncode(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
		}
	}
	return b.String()
}

// ---- XML responses -------------------------------------------------------

func writeXML(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(v)
}

type s3Error struct {
	XMLName xml.Name `xml:"Error"`
	Code    string   `xml:"Code"`
	Message string   `xml:"Message"`
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeXML(w, status, s3Error{Code: code, Message: msg})
}

// ---- storage layout ------------------------------------------------------

func dataRoot(app core.App) string {
	return filepath.Join(app.DataDir(), "s3")
}

func objectPath(app core.App, bucket, key string) (string, error) {
	if !bucketShape.MatchString(bucket) || key == "" || len(key) > 1024 || strings.Contains(key, "..") || strings.HasPrefix(key, "/") {
		return "", errInput
	}
	root := filepath.Join(dataRoot(app), "objects", bucket)
	clean := filepath.Clean(filepath.Join(root, key))
	if !strings.HasPrefix(clean, root+string(os.PathSeparator)) {
		return "", errInput
	}
	return clean, nil
}

// ---- the endpoint --------------------------------------------------------

type object struct {
	Bucket  string `db:"bucket"`
	Key     string `db:"key"`
	Size    int64  `db:"size"`
	Etag    string `db:"etag"`
	Content string `db:"content_type"`
	Mod     int64  `db:"modified"`
}

func serveS3(app core.App, lifecycle *storageLifecycle) func(e *core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		w, r := e.Response, e.Request
		payloadHash := r.Header.Get("X-Amz-Content-Sha256")
		if payloadHash == "" {
			payloadHash = "UNSIGNED-PAYLOAD"
		}
		if _, err := verifySigV4(app, r, payloadHash); err != nil {
			writeErr(w, http.StatusForbidden, "SignatureDoesNotMatch", "The request signature does not match.")
			return nil
		}
		rest := strings.TrimPrefix(r.URL.Path, Base)
		rest = strings.TrimPrefix(rest, "/")
		bucket, key, _ := strings.Cut(rest, "/")
		q := r.URL.Query()
		if bucket != "" && r.Method != http.MethodGet && r.Method != http.MethodHead {
			guard := lifecycle.bucketLock(bucket)
			guard.RLock()
			defer guard.RUnlock()
		}

		switch {
		case bucket == "":
			// ListBuckets
			if r.Method != http.MethodGet {
				writeErr(w, http.StatusMethodNotAllowed, "MethodNotAllowed", "Only GET on the service.")
				return nil
			}
			return handleListBuckets(e)
		case key == "" && r.Method == http.MethodPut:
			return handleCreateBucket(e, bucket)
		case key == "" && r.Method == http.MethodDelete:
			return handleDeleteBucket(e, bucket)
		case key == "" && r.Method == http.MethodGet:
			return handleListObjects(e, bucket, q)
		case r.Method == http.MethodPut && q.Get("uploadId") != "" && q.Get("partNumber") != "":
			return handleUploadPart(e, bucket, key, q)
		case r.Method == http.MethodPut:
			return handlePutObject(e, bucket, key)
		case r.Method == http.MethodGet || r.Method == http.MethodHead:
			return handleGetObject(e, bucket, key, r.Method == http.MethodHead)
		case r.Method == http.MethodDelete && q.Get("uploadId") != "":
			return handleAbortMultipart(e, bucket, key, q)
		case r.Method == http.MethodDelete:
			return handleDeleteObject(e, bucket, key)
		case r.Method == http.MethodPost && q.Has("uploads"):
			return handleCreateMultipart(e, bucket, key)
		case r.Method == http.MethodPost && q.Get("uploadId") != "":
			return handleCompleteMultipart(e, bucket, key, q)
		}
		writeErr(w, http.StatusNotImplemented, "NotImplemented", "This S3 operation is not supported.")
		return nil
	}
}

// ListAllMyBucketsResult
type listBucketsResult struct {
	XMLName xml.Name `xml:"ListAllMyBucketsResult"`
	Xmlns   string   `xml:"xmlns,attr"`
	Buckets []struct {
		Name         string `xml:"Name"`
		CreationDate string `xml:"CreationDate"`
	} `xml:"Buckets>Bucket"`
}

func handleListBuckets(e *core.RequestEvent) error {
	rows := []struct {
		Bucket string `db:"bucket"`
		Mod    int64  `db:"m"`
	}{}
	if err := e.App.DB().NewQuery("SELECT bucket, MIN(modified) AS m FROM " + objectsTable + " GROUP BY bucket ORDER BY bucket").All(&rows); err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not list buckets.")
		return nil
	}
	// include empty buckets (created but no objects yet)
	var extra []string
	if err := e.App.DB().NewQuery("SELECT name FROM _nb_s3_buckets ORDER BY name").Column(&extra); err == nil {
		seen := map[string]bool{}
		for _, r := range rows {
			seen[r.Bucket] = true
		}
		for _, b := range extra {
			if !seen[b] {
				rows = append(rows, struct {
					Bucket string `db:"bucket"`
					Mod    int64  `db:"m"`
				}{Bucket: b})
			}
		}
	}
	out := listBucketsResult{Xmlns: "http://s3.amazonaws.com/doc/2006-03-01/"}
	for _, r := range rows {
		out.Buckets = append(out.Buckets, struct {
			Name         string `xml:"Name"`
			CreationDate string `xml:"CreationDate"`
		}{Name: r.Bucket, CreationDate: time.UnixMilli(r.Mod).UTC().Format(time.RFC3339)})
	}
	writeXML(e.Response, 200, out)
	return nil
}

func handleCreateBucket(e *core.RequestEvent, bucket string) error {
	if !bucketShape.MatchString(bucket) {
		writeErr(e.Response, 400, "InvalidBucketName", "Bucket names are 3-63 lowercase letters, digits, dots and hyphens.")
		return nil
	}
	if _, err := e.App.DB().NewQuery("INSERT OR IGNORE INTO _nb_s3_buckets(name,created) VALUES({:n},{:t})").Bind(dbx.Params{"n": bucket, "t": time.Now().UnixMilli()}).Execute(); err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not create the bucket.")
		return nil
	}
	if err := os.MkdirAll(filepath.Join(dataRoot(e.App), "objects", bucket), 0o755); err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not create the bucket.")
		return nil
	}
	e.Response.WriteHeader(200)
	return nil
}

func handleDeleteBucket(e *core.RequestEvent, bucket string) error {
	var n int
	if err := e.App.DB().NewQuery("SELECT count(*) FROM " + objectsTable + " WHERE bucket={:b}").Bind(dbx.Params{"b": bucket}).Row(&n); err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not read the bucket.")
		return nil
	}
	if n > 0 {
		writeErr(e.Response, 409, "BucketNotEmpty", "The bucket still has objects.")
		return nil
	}
	_, _ = e.App.DB().NewQuery("DELETE FROM _nb_s3_buckets WHERE name={:n}").Bind(dbx.Params{"n": bucket}).Execute()
	_ = os.RemoveAll(filepath.Join(dataRoot(e.App), "objects", bucket))
	e.Response.WriteHeader(204)
	return nil
}

type listResult struct {
	XMLName     xml.Name `xml:"ListBucketResult"`
	Xmlns       string   `xml:"xmlns,attr"`
	Name        string   `xml:"Name"`
	Prefix      string   `xml:"Prefix"`
	KeyCount    int      `xml:"KeyCount"`
	MaxKeys     int      `xml:"MaxKeys"`
	IsTruncated bool     `xml:"IsTruncated"`
	Token       string   `xml:"NextContinuationToken,omitempty"`
	Contents    []struct {
		Key          string `xml:"Key"`
		LastModified string `xml:"LastModified"`
		ETag         string `xml:"ETag"`
		Size         int64  `xml:"Size"`
		StorageClass string `xml:"StorageClass"`
	} `xml:"Contents"`
}

func handleListObjects(e *core.RequestEvent, bucket string, q url.Values) error {
	prefix := q.Get("prefix")
	maxKeys := 1000
	if v := q.Get("max-keys"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 1000 {
			maxKeys = n
		}
	}
	criteria := "bucket={:b} AND key>={:start}"
	p := dbx.Params{"b": bucket, "start": prefix, "limit": maxKeys + 1}
	if token := q.Get("continuation-token"); token != "" {
		criteria = "bucket={:b} AND key>{:token} AND key>={:start}"
		p["token"] = token
	}
	if prefix != "" {
		criteria += " AND key LIKE {:like} ESCAPE '\\'"
		p["like"] = likeEscape(prefix) + "%"
	}
	rows := []object{}
	if err := e.App.DB().NewQuery("SELECT bucket,key,size,etag,content_type,modified FROM " + objectsTable + " WHERE " + criteria + " ORDER BY key LIMIT {:limit}").Bind(p).All(&rows); err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not list objects.")
		return nil
	}
	out := listResult{Xmlns: "http://s3.amazonaws.com/doc/2006-03-01/", Name: bucket, Prefix: prefix, MaxKeys: maxKeys}
	if len(rows) > maxKeys {
		rows = rows[:maxKeys]
		out.IsTruncated = true
		out.Token = rows[len(rows)-1].Key
	}
	out.KeyCount = len(rows)
	for _, o := range rows {
		out.Contents = append(out.Contents, struct {
			Key          string `xml:"Key"`
			LastModified string `xml:"LastModified"`
			ETag         string `xml:"ETag"`
			Size         int64  `xml:"Size"`
			StorageClass string `xml:"StorageClass"`
		}{Key: o.Key, LastModified: time.UnixMilli(o.Mod).UTC().Format(time.RFC3339), ETag: `"` + o.Etag + `"`, Size: o.Size, StorageClass: "STANDARD"})
	}
	writeXML(e.Response, 200, out)
	return nil
}

func likeEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func handlePutObject(e *core.RequestEvent, bucket, key string) error {
	path, err := objectPath(e.App, bucket, key)
	if err != nil {
		writeErr(e.Response, 400, "InvalidArgument", "Invalid bucket or key.")
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not store the object.")
		return nil
	}
	tmp := path + ".nb-tmp"
	f, err := os.Create(tmp)
	if err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not store the object.")
		return nil
	}
	h := md5.New()
	size, err := io.Copy(io.MultiWriter(f, h), e.Request.Body)
	if err != nil {
		f.Close()
		os.Remove(tmp)
		writeErr(e.Response, 500, "InternalError", "Could not store the object.")
		return nil
	}
	f.Close()
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		writeErr(e.Response, 500, "InternalError", "Could not store the object.")
		return nil
	}
	etag := hex.EncodeToString(h.Sum(nil))
	ct := e.Request.Header.Get("Content-Type")
	p := dbx.Params{"b": bucket, "k": key, "size": size, "etag": etag, "ct": ct, "now": time.Now().UnixMilli()}
	if _, err := e.App.DB().NewQuery(`INSERT INTO ` + objectsTable + `(bucket,key,size,etag,content_type,modified) VALUES({:b},{:k},{:size},{:etag},{:ct},{:now})
  ON CONFLICT(bucket,key) DO UPDATE SET size={:size},etag={:etag},content_type={:ct},modified={:now}`).Bind(p).Execute(); err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not index the object.")
		return nil
	}
	e.Response.Header().Set("ETag", `"`+etag+`"`)
	e.Response.WriteHeader(200)
	return nil
}

func handleGetObject(e *core.RequestEvent, bucket, key string, headOnly bool) error {
	var o object
	if err := e.App.DB().NewQuery("SELECT bucket,key,size,etag,content_type,modified FROM " + objectsTable + " WHERE bucket={:b} AND key={:k}").Bind(dbx.Params{"b": bucket, "k": key}).One(&o); err != nil {
		writeErr(e.Response, 404, "NoSuchKey", "The specified key does not exist.")
		return nil
	}
	path, err := objectPath(e.App, bucket, key)
	if err != nil {
		writeErr(e.Response, 400, "InvalidArgument", "Invalid bucket or key.")
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		writeErr(e.Response, 404, "NoSuchKey", "The specified key does not exist.")
		return nil
	}
	defer f.Close()
	w := e.Response
	w.Header().Set("ETag", `"`+o.Etag+`"`)
	w.Header().Set("Last-Modified", time.UnixMilli(o.Mod).UTC().Format(http.TimeFormat))
	if o.Content != "" {
		w.Header().Set("Content-Type", o.Content)
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	// single-range reads (bytes=start-end, bytes=start-, bytes=-suffix)
	start, end := int64(0), o.Size-1
	if rng := e.Request.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
		spec := strings.TrimPrefix(rng, "bytes=")
		if lo, hi, ok := strings.Cut(spec, "-"); ok && !strings.Contains(hi, "-") {
			if lo == "" {
				if n, err := strconv.ParseInt(hi, 10, 64); err == nil && n > 0 {
					if n > o.Size {
						n = o.Size
					}
					start = o.Size - n
				}
			} else if n, err := strconv.ParseInt(lo, 10, 64); err == nil && n >= 0 && n < o.Size {
				start = n
				if hi != "" {
					if m, err := strconv.ParseInt(hi, 10, 64); err == nil && m >= start && m < o.Size {
						end = m
					}
				}
			}
		}
	}
	length := end - start + 1
	if length <= 0 || start < 0 {
		w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(o.Size, 10))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return nil
	}
	w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	w.Header().Set("Accept-Ranges", "bytes")
	status := 200
	if start != 0 || end != o.Size-1 {
		status = http.StatusPartialContent
		w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end, 10)+"/"+strconv.FormatInt(o.Size, 10))
	}
	w.WriteHeader(status)
	if !headOnly {
		if _, err := f.Seek(start, io.SeekStart); err == nil {
			_, _ = io.CopyN(w, f, length)
		}
	}
	return nil
}

func handleDeleteObject(e *core.RequestEvent, bucket, key string) error {
	path, err := objectPath(e.App, bucket, key)
	if err != nil {
		writeErr(e.Response, 400, "InvalidArgument", "Invalid bucket or key.")
		return nil
	}
	_, _ = e.App.DB().NewQuery("DELETE FROM " + objectsTable + " WHERE bucket={:b} AND key={:k}").Bind(dbx.Params{"b": bucket, "k": key}).Execute()
	_ = os.Remove(path)
	e.Response.WriteHeader(204)
	return nil
}
