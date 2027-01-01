// Package uploads adds resumable uploads for large files.
//
// It speaks a subset of the tus 1.0.0 protocol (creation, HEAD, PATCH,
// termination), so standard tus clients work, and it adds one NovaBase call to
// attach the finished upload to a record file field.
//
//	POST   /api/novabase/uploads              Upload-Length: N, Upload-Metadata: filename <b64>   -> 201 + Location
//	HEAD   /api/novabase/uploads/{id}         -> Upload-Offset, Upload-Length
//	PATCH  /api/novabase/uploads/{id}         Upload-Offset: X, Content-Type: application/offset+octet-stream
//	DELETE /api/novabase/uploads/{id}         abort and delete the partial file
//	POST   /api/novabase/uploads/{id}/attach  {"collection","record","field"}
//
// Only an authenticated user (or superuser) can upload. An upload can be seen
// and continued only by the auth record that created it. Attaching needs the
// caller to pass the collection's update rule for the target record, and
// respects the field's max size and mime type settings.
// Partial uploads older than 24 hours are deleted.
package uploads

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/segz7448/novabase/tools/router"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/filesystem"
)

const (
	tusVersion = "1.0.0"
	// MaxUploadSize is the largest upload accepted (default 20 GiB).
	MaxUploadSize = int64(20) << 30
	maxChunk      = int64(512) << 20
	ttl           = 24 * time.Hour
)

var idRe = regexp.MustCompile(`^[a-f0-9]{32}$`)

type meta struct {
	ID       string    `json:"id"`
	Owner    string    `json:"owner"`
	Filename string    `json:"filename"`
	Length   int64     `json:"length"`
	Created  time.Time `json:"created"`
}

type plugin struct {
	app  core.App
	wake func()
	mu   sync.Mutex // serializes writes per process, simple and enough for one binary
}

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App) {
	p := &plugin{app: app}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		g := e.Router.Group("/api/novabase/uploads")
		g.Bind(apis.RequireAuth())
		g.POST("", p.create).Unbind(apis.DefaultBodyLimitMiddlewareId)
		g.HEAD("/{id}", p.head)
		g.PATCH("/{id}", p.patch).Unbind(apis.DefaultBodyLimitMiddlewareId).Bind(apis.BodyLimit(0))
		g.DELETE("/{id}", p.del)
		g.POST("/{id}/attach", p.attach)
		g.OPTIONS("", p.options)
		return e.Next()
	})
	p.wake = core.QuietCron(app, "novabaseUploadsCleanup", "17 * * * *", func() (bool, error) {
		entries, err := os.ReadDir(p.dir())
		if os.IsNotExist(err) {
			return false, nil
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".json") {
				return true, nil
			}
		}
		return false, err
	}, p.cleanup)
}

func (p *plugin) dir() string { return filepath.Join(p.app.DataDir(), "uploads_tmp") }

func (p *plugin) tusHeaders(e *core.RequestEvent) {
	h := e.Response.Header()
	h.Set("Tus-Resumable", tusVersion)
	h.Set("Cache-Control", "no-store")
}

func (p *plugin) options(e *core.RequestEvent) error {
	p.tusHeaders(e)
	e.Response.Header().Set("Tus-Version", tusVersion)
	e.Response.Header().Set("Tus-Extension", "creation,termination")
	e.Response.Header().Set("Tus-Max-Size", strconv.FormatInt(MaxUploadSize, 10))
	return e.NoContent(http.StatusNoContent)
}

func owner(e *core.RequestEvent) string {
	if e.Auth == nil {
		return ""
	}
	return e.Auth.Collection().Id + ":" + e.Auth.Id
}

func (p *plugin) load(e *core.RequestEvent) (*meta, error) {
	id := e.Request.PathValue("id")
	if !idRe.MatchString(id) {
		return nil, e.NotFoundError("", nil)
	}
	b, err := os.ReadFile(filepath.Join(p.dir(), id+".json"))
	if err != nil {
		return nil, e.NotFoundError("", nil)
	}
	m := &meta{}
	if json.Unmarshal(b, m) != nil || m.Owner != owner(e) {
		return nil, e.NotFoundError("", nil)
	}
	return m, nil
}

func (p *plugin) size(id string) int64 {
	st, err := os.Stat(filepath.Join(p.dir(), id+".part"))
	if err != nil {
		return 0
	}
	return st.Size()
}

func (p *plugin) create(e *core.RequestEvent) error {
	p.tusHeaders(e)
	length, err := strconv.ParseInt(e.Request.Header.Get("Upload-Length"), 10, 64)
	if err != nil || length < 0 {
		return e.BadRequestError("Upload-Length header is required.", nil)
	}
	if length > MaxUploadSize {
		return apis.NewApiError(http.StatusRequestEntityTooLarge, "Upload is too large.", nil)
	}
	name := "upload.bin"
	for _, kv := range strings.Split(e.Request.Header.Get("Upload-Metadata"), ",") {
		parts := strings.Fields(strings.TrimSpace(kv))
		if len(parts) == 2 && parts[0] == "filename" {
			if b, err := base64.StdEncoding.DecodeString(parts[1]); err == nil && len(b) > 0 {
				name = filepath.Base(string(b))
			}
		}
	}
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	id := hex.EncodeToString(raw)
	if err := os.MkdirAll(p.dir(), 0o755); err != nil {
		return e.InternalServerError("", err)
	}
	m := &meta{ID: id, Owner: owner(e), Filename: name, Length: length, Created: time.Now().UTC()}
	b, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(p.dir(), id+".json"), b, 0o644); err != nil {
		return e.InternalServerError("", err)
	}
	if err := os.WriteFile(filepath.Join(p.dir(), id+".part"), nil, 0o644); err != nil {
		return e.InternalServerError("", err)
	}
	p.wake()
	e.Response.Header().Set("Location", "/api/novabase/uploads/"+id)
	return e.NoContent(http.StatusCreated)
}

func (p *plugin) head(e *core.RequestEvent) error {
	p.tusHeaders(e)
	m, err := p.load(e)
	if err != nil {
		return err
	}
	e.Response.Header().Set("Upload-Offset", strconv.FormatInt(p.size(m.ID), 10))
	e.Response.Header().Set("Upload-Length", strconv.FormatInt(m.Length, 10))
	return e.NoContent(http.StatusOK)
}

func (p *plugin) patch(e *core.RequestEvent) error {
	p.tusHeaders(e)
	m, err := p.load(e)
	if err != nil {
		return err
	}
	if e.Request.Header.Get("Content-Type") != "application/offset+octet-stream" {
		return apis.NewApiError(http.StatusUnsupportedMediaType, "Content-Type must be application/offset+octet-stream.", nil)
	}
	want, err := strconv.ParseInt(e.Request.Header.Get("Upload-Offset"), 10, 64)
	if err != nil {
		return e.BadRequestError("Upload-Offset header is required.", nil)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	cur := p.size(m.ID)
	if want != cur {
		e.Response.Header().Set("Upload-Offset", strconv.FormatInt(cur, 10))
		return apis.NewApiError(http.StatusConflict, "Offset mismatch. Server offset is "+strconv.FormatInt(cur, 10)+".", nil)
	}
	room := m.Length - cur
	if room <= 0 {
		return e.BadRequestError("Upload is already complete.", nil)
	}
	f, err := os.OpenFile(filepath.Join(p.dir(), m.ID+".part"), os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return e.InternalServerError("", err)
	}
	defer f.Close()
	lim := maxChunk
	if room < lim {
		lim = room
	}
	// read one byte past the limit to detect an oversized chunk
	n, err := io.Copy(f, io.LimitReader(e.Request.Body, lim+1))
	if n > lim {
		// keep what fits, reject the rest
		_ = f.Truncate(cur + lim)
		return apis.NewApiError(http.StatusRequestEntityTooLarge, "Chunk exceeds the declared upload length or the chunk limit.", nil)
	}
	// a dropped connection keeps the bytes already written, the client resumes from HEAD
	e.Response.Header().Set("Upload-Offset", strconv.FormatInt(cur+n, 10))
	if err != nil {
		return e.BadRequestError("Upload interrupted. Resume from the current offset.", nil)
	}
	return e.NoContent(http.StatusNoContent)
}

func (p *plugin) del(e *core.RequestEvent) error {
	p.tusHeaders(e)
	m, err := p.load(e)
	if err != nil {
		return err
	}
	p.remove(m.ID)
	return e.NoContent(http.StatusNoContent)
}

func (p *plugin) remove(id string) {
	_ = os.Remove(filepath.Join(p.dir(), id+".part"))
	_ = os.Remove(filepath.Join(p.dir(), id+".json"))
	if p.wake != nil {
		p.wake()
	}
}

type attachBody struct {
	Collection string `json:"collection"`
	Record     string `json:"record"`
	Field      string `json:"field"`
}

func (p *plugin) attach(e *core.RequestEvent) error {
	m, err := p.load(e)
	if err != nil {
		return err
	}
	if p.size(m.ID) != m.Length {
		return e.BadRequestError("Upload is not complete yet.", nil)
	}
	var b attachBody
	if err := e.BindBody(&b); err != nil || b.Collection == "" || b.Record == "" || b.Field == "" {
		return e.BadRequestError("collection, record and field are required.", nil)
	}
	col, err := p.app.FindCachedCollectionByNameOrId(b.Collection)
	if err != nil || col.IsView() {
		return e.NotFoundError("Missing collection.", nil)
	}
	rec, err := p.app.FindRecordById(col, b.Record)
	if err != nil {
		return e.NotFoundError("Missing record.", nil)
	}
	info, err := e.RequestInfo()
	if err != nil {
		return e.InternalServerError("", err)
	}
	if !e.HasSuperuserAuth() {
		ok, err := p.app.CanAccessRecord(rec, info, col.UpdateRule)
		if err != nil || !ok {
			return e.ForbiddenError("You are not allowed to update this record.", nil)
		}
	}
	fld, _ := col.Fields.GetByName(b.Field).(*core.FileField)
	if fld == nil {
		return e.BadRequestError("Field is not a file field.", nil)
	}
	if fld.MaxSize > 0 && m.Length > fld.MaxSize {
		return e.BadRequestError("File is larger than the field's max size.", nil)
	}
	file, err := filesystem.NewFileFromPath(filepath.Join(p.dir(), m.ID+".part"))
	if err != nil {
		return e.InternalServerError("", err)
	}
	file.OriginalName = m.Filename
	file.Name = file.OriginalName
	if fld.IsMultiple() {
		rec.Set(b.Field+"+", file)
	} else {
		rec.Set(b.Field, file)
	}
	// the upload takes a while: write only this field, on top of the files
	// stored by then, and only if the record may still be updated
	rec.WriteChangedFieldsOnce()
	rec.WillRebaseFiles(b.Field)
	rec.GuardWrite(func(tx core.App) error {
		if !e.HasSuperuserAuth() {
			if ok, err := tx.CanAccessRecord(rec, info, col.UpdateRule); err != nil || !ok {
				return router.NewForbiddenError("You are not allowed to update this record.", nil)
			}
		}
		return rec.RebaseFiles(tx, b.Field)
	})
	if err := p.app.Save(rec); err != nil {
		var apiErr *router.ApiError
		if errors.As(err, &apiErr) {
			return apiErr
		}
		return e.BadRequestError("Could not attach the file: "+err.Error(), nil)
	}
	p.remove(m.ID)
	return e.JSON(http.StatusOK, map[string]any{"record": rec.Id, "field": b.Field, "files": rec.GetStringSlice(b.Field)})
}

func (p *plugin) cleanup() {
	ents, _ := os.ReadDir(p.dir())
	for _, en := range ents {
		if !strings.HasSuffix(en.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(p.dir(), en.Name()))
		if err != nil {
			continue
		}
		m := &meta{}
		if json.Unmarshal(b, m) == nil && time.Since(m.Created) > ttl {
			p.remove(m.ID)
		}
	}
}
