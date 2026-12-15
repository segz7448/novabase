package s3

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

// Multipart uploads: parts stream to disk under the data directory and are
// assembled on completion, matching S3 semantics (including the composite
// ETag: md5 of the concatenated part md5s, dash, part count).

type initiateResult struct {
	XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
	Xmlns    string   `xml:"xmlns,attr"`
	Bucket   string   `xml:"Bucket"`
	Key      string   `xml:"Key"`
	UploadId string   `xml:"UploadId"`
}

func handleCreateMultipart(e *core.RequestEvent, bucket, key string) error {
	if _, err := objectPath(e.App, bucket, key); err != nil {
		writeErr(e.Response, 400, "InvalidArgument", "Invalid bucket or key.")
		return nil
	}
	var stamp [12]byte
	if _, err := rand.Read(stamp[:]); err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not start the upload.")
		return nil
	}
	upload := hex.EncodeToString(stamp[:]) + "." + strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := os.MkdirAll(partDir(e.App, upload), 0o755); err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not start the upload.")
		return nil
	}
	ct := e.Request.Header.Get("Content-Type")
	p := dbx.Params{"u": upload, "b": bucket, "k": key, "part": 0, "size": -1, "etag": ct, "now": time.Now().UnixMilli()}
	// part 0 is the upload marker row; its etag column carries the content type
	if _, err := e.App.DB().NewQuery("INSERT INTO " + partsTable + "(upload,bucket,key,part,size,etag,created) VALUES({:u},{:b},{:k},{:part},{:size},{:etag},{:now})").Bind(p).Execute(); err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not start the upload.")
		return nil
	}
	writeXML(e.Response, 200, initiateResult{Xmlns: "http://s3.amazonaws.com/doc/2006-03-01/", Bucket: bucket, Key: key, UploadId: upload})
	return nil
}

func partDir(app core.App, upload string) string {
	return filepath.Join(dataRoot(app), "parts", upload)
}

func handleUploadPart(e *core.RequestEvent, bucket, key string, q url.Values) error {
	upload := first(q, "uploadId")
	part, err := strconv.Atoi(first(q, "partNumber"))
	if upload == "" || part < 1 || part > 10000 {
		writeErr(e.Response, 400, "InvalidArgument", "Invalid upload id or part number.")
		return nil
	}
	if !uploadExists(e.App, upload, bucket, key) {
		writeErr(e.Response, 404, "NoSuchUpload", "The upload id does not exist.")
		return nil
	}
	path := filepath.Join(partDir(e.App, upload), strconv.Itoa(part)+".part")
	f, err := os.Create(path)
	if err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not store the part.")
		return nil
	}
	h := md5.New()
	size, err := io.Copy(io.MultiWriter(f, h), e.Request.Body)
	f.Close()
	if err != nil {
		os.Remove(path)
		writeErr(e.Response, 500, "InternalError", "Could not store the part.")
		return nil
	}
	etag := hex.EncodeToString(h.Sum(nil))
	p := dbx.Params{"u": upload, "b": bucket, "k": key, "part": part, "size": size, "etag": etag, "now": time.Now().UnixMilli()}
	if _, err := e.App.DB().NewQuery(`INSERT INTO ` + partsTable + `(upload,bucket,key,part,size,etag,created) VALUES({:u},{:b},{:k},{:part},{:size},{:etag},{:now})
  ON CONFLICT(upload,part) DO UPDATE SET size={:size},etag={:etag},created={:now}`).Bind(p).Execute(); err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not index the part.")
		return nil
	}
	e.Response.Header().Set("ETag", `"`+etag+`"`)
	e.Response.WriteHeader(200)
	return nil
}

func uploadExists(app core.App, upload, bucket, key string) bool {
	var n int
	err := app.DB().NewQuery("SELECT count(*) FROM " + partsTable + " WHERE upload={:u} AND bucket={:b} AND key={:k} AND part=0").
		Bind(dbx.Params{"u": upload, "b": bucket, "k": key}).Row(&n)
	return err == nil && n > 0
}

func first(q url.Values, k string) string {
	if v, ok := q[k]; ok && len(v) > 0 {
		return v[0]
	}
	return ""
}

type completeInput struct {
	XMLName xml.Name `xml:"CompleteMultipartUpload"`
	Parts   []struct {
		Part int    `xml:"PartNumber"`
		ETag string `xml:"ETag"`
	} `xml:"Part"`
}

type completeResult struct {
	XMLName  xml.Name `xml:"CompleteMultipartUploadResult"`
	Xmlns    string   `xml:"xmlns,attr"`
	Location string   `xml:"Location"`
	Bucket   string   `xml:"Bucket"`
	Key      string   `xml:"Key"`
	ETag     string   `xml:"ETag"`
}

func handleCompleteMultipart(e *core.RequestEvent, bucket, key string, q url.Values) error {
	upload := first(q, "uploadId")
	if upload == "" || !uploadExists(e.App, upload, bucket, key) {
		writeErr(e.Response, 404, "NoSuchUpload", "The upload id does not exist.")
		return nil
	}
	var in completeInput
	if err := xml.NewDecoder(e.Request.Body).Decode(&in); err != nil || len(in.Parts) == 0 {
		writeErr(e.Response, 400, "MalformedXML", "Pass the part list as CompleteMultipartUpload XML.")
		return nil
	}
	sort.Slice(in.Parts, func(i, j int) bool { return in.Parts[i].Part < in.Parts[j].Part })
	// fetch the stored part etags
	rows := []struct {
		Part int    `db:"part"`
		Size int64  `db:"size"`
		Etag string `db:"etag"`
	}{}
	if err := e.App.DB().NewQuery("SELECT part,size,etag FROM " + partsTable + " WHERE upload={:u} AND part>0 ORDER BY part").Bind(dbx.Params{"u": upload}).All(&rows); err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not read the parts.")
		return nil
	}
	stored := map[int]struct {
		Size int64
		Etag string
	}{}
	for _, r := range rows {
		stored[r.Part] = struct {
			Size int64
			Etag string
		}{r.Size, r.Etag}
	}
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
	out, err := os.Create(tmp)
	if err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not store the object.")
		return nil
	}
	composite := md5.New()
	var total int64
	for _, want := range in.Parts {
		st, ok := stored[want.Part]
		if !ok || st.Etag != trimETag(want.ETag) {
			out.Close()
			os.Remove(tmp)
			writeErr(e.Response, 400, "InvalidPart", "One or more parts are missing or their ETag does not match.")
			return nil
		}
		pf, err := os.Open(filepath.Join(partDir(e.App, upload), strconv.Itoa(want.Part)+".part"))
		if err != nil {
			out.Close()
			os.Remove(tmp)
			writeErr(e.Response, 400, "InvalidPart", "One or more parts are missing.")
			return nil
		}
		n, err := io.Copy(out, pf)
		pf.Close()
		if err != nil {
			out.Close()
			os.Remove(tmp)
			writeErr(e.Response, 500, "InternalError", "Could not assemble the object.")
			return nil
		}
		total += n
		raw, _ := hex.DecodeString(st.Etag)
		composite.Write(raw)
	}
	out.Close()
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		writeErr(e.Response, 500, "InternalError", "Could not store the object.")
		return nil
	}
	etag := hex.EncodeToString(composite.Sum(nil)) + "-" + strconv.Itoa(len(in.Parts))
	// content type came in on the create call, stored on the marker row
	var ct string
	_ = e.App.DB().NewQuery("SELECT etag FROM " + partsTable + " WHERE upload={:u} AND part=0").Bind(dbx.Params{"u": upload}).Row(&ct)
	p := dbx.Params{"b": bucket, "k": key, "size": total, "etag": etag, "ct": ct, "now": time.Now().UnixMilli()}
	if _, err := e.App.DB().NewQuery(`INSERT INTO ` + objectsTable + `(bucket,key,size,etag,content_type,modified) VALUES({:b},{:k},{:size},{:etag},{:ct},{:now})
  ON CONFLICT(bucket,key) DO UPDATE SET size={:size},etag={:etag},content_type={:ct},modified={:now}`).Bind(p).Execute(); err != nil {
		writeErr(e.Response, 500, "InternalError", "Could not index the object.")
		return nil
	}
	cleanupUpload(e.App, upload)
	location := Base + "/" + bucket + "/" + key
	writeXML(e.Response, 200, completeResult{Xmlns: "http://s3.amazonaws.com/doc/2006-03-01/", Location: location, Bucket: bucket, Key: key, ETag: `"` + etag + `"`})
	return nil
}

// trimETag normalizes an ETag header value for comparison.
func trimETag(etag string) string {
	for len(etag) > 0 && (etag[0] == '"' || etag[0] == ' ') {
		etag = etag[1:]
	}
	for len(etag) > 0 && (etag[len(etag)-1] == '"' || etag[len(etag)-1] == ' ') {
		etag = etag[:len(etag)-1]
	}
	return etag
}

func handleAbortMultipart(e *core.RequestEvent, bucket, key string, q url.Values) error {
	upload := first(q, "uploadId")
	if upload == "" || !uploadExists(e.App, upload, bucket, key) {
		writeErr(e.Response, 404, "NoSuchUpload", "The upload id does not exist.")
		return nil
	}
	cleanupUpload(e.App, upload)
	e.Response.WriteHeader(204)
	return nil
}

func cleanupUpload(app core.App, upload string) {
	_, _ = app.DB().NewQuery("DELETE FROM " + partsTable + " WHERE upload={:u}").Bind(dbx.Params{"u": upload}).Execute()
	_ = os.RemoveAll(partDir(app, upload))
}
