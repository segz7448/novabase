package contractguard

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/openapispec"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/router"
)

type state struct {
	*compiled
	checks     atomic.Uint64
	violations atomic.Uint64
	blocked    atomic.Uint64
}

type service struct {
	current atomic.Pointer[state]
	writeMu sync.Mutex
}

// Register enables live checks only after a superuser explicitly saves a policy.
func Register(app core.App) {
	p := &service{}
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if _, err := e.App.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_api_contract (id INTEGER PRIMARY KEY CHECK (id=1), mode TEXT NOT NULL, document TEXT NOT NULL)`).Execute(); err != nil {
			return err
		}
		apis.SetInternalRequestValidator(e.App, p.internalRequest)
		var mode, document string
		err := e.App.DB().NewQuery(`SELECT mode,document FROM _nb_api_contract WHERE id=1`).Row(&mode, &document)
		if errors.Is(err, sql.ErrNoRows) {
			p.current.Store(&state{compiled: &compiled{Mode: "off"}})
			return nil
		}
		if err != nil {
			return err
		}
		c, err := compile(mode, json.RawMessage(document))
		if err != nil {
			return fmt.Errorf("stored API Contract Guard policy: %w", err)
		}
		p.current.Store(&state{compiled: c})
		return nil
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.Bind(&hook.Handler[*core.RequestEvent]{Id: "nbAPIContractGuard", Priority: apis.DefaultBodyLimitMiddlewarePriority + 20, Func: p.guard})
		g := e.Router.Group("/api/novabase/api-contract").Bind(apis.RequireSuperuserAuth(), apis.SkipSuccessActivityLog())
		g.GET("", p.get)
		g.PUT("", p.save).Bind(apis.BodyLimit(maxSpec + 4096))
		g.GET("/generated", p.generated)
		g.POST("/preview", p.preview).Bind(apis.BodyLimit(maxSpec + 4096))
		return e.Next()
	})
}

func (p *service) get(e *core.RequestEvent) error {
	s := p.current.Load()
	return e.JSON(http.StatusOK, map[string]any{"mode": s.Mode, "document": s.Document, "guardedOperations": s.Count, "checked": s.checks.Load(), "violations": s.violations.Load(), "blocked": s.blocked.Load()})
}

func (p *service) generated(e *core.RequestEvent) error {
	cols, err := e.App.FindAllCollections()
	if err != nil {
		return e.InternalServerError("Could not load collections.", nil)
	}
	spec, err := openapispec.Build(cols, "1.0.0")
	if err != nil {
		return e.BadRequestError("Could not generate a contract from collections.", nil)
	}
	return e.JSON(http.StatusOK, spec)
}

func verifyPolicy(e *core.RequestEvent) (*compiled, error) {
	var form struct {
		Mode     string          `json:"mode"`
		Document json.RawMessage `json:"document"`
	}
	if !jsonContent(e.Request.Header.Get("Content-Type")) {
		return nil, e.BadRequestError("Send a JSON policy.", nil)
	}
	if err := e.BindBody(&form); err != nil {
		return nil, e.BadRequestError("Invalid contract policy JSON.", nil)
	}
	c, err := compile(form.Mode, form.Document)
	if err != nil {
		return nil, e.BadRequestError(err.Error(), nil)
	}
	return c, nil
}

func (p *service) preview(e *core.RequestEvent) error {
	c, err := verifyPolicy(e)
	if err != nil {
		return err
	}
	operations := []string{}
	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "TRACE"} {
		for _, r := range c.byMethod[method] {
			operations = append(operations, r.Method+" "+r.Path)
		}
	}
	return e.JSON(http.StatusOK, map[string]any{"guardedOperations": c.Count, "operations": operations})
}

func (p *service) save(e *core.RequestEvent) error {
	c, err := verifyPolicy(e)
	if err != nil {
		return err
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if _, err = e.App.DB().NewQuery(`INSERT INTO _nb_api_contract (id,mode,document) VALUES (1,{:mode},{:document}) ON CONFLICT(id) DO UPDATE SET mode=excluded.mode,document=excluded.document`).Bind(dbx.Params{"mode": c.Mode, "document": string(c.Document)}).Execute(); err != nil {
		return e.InternalServerError("Could not save the contract.", nil)
	}
	p.current.Store(&state{compiled: c})
	return p.get(e)
}

func (c *compiled) match(app core.App, method string, target *url.URL) *rule {
	candidates := c.byMethod[method]
	if len(candidates) == 0 || !strings.HasPrefix(target.Path, "/api/") {
		return nil
	}
	path := target.EscapedPath()
	if !strings.HasPrefix(path, "/") || len(path) > 8192 {
		return nil
	}
	parts := strings.Split(path[1:], "/")
	for i := range parts {
		var err error
		parts[i], err = url.PathUnescape(parts[i])
		if err != nil {
			return nil
		}
	}
	var name string
	if len(parts) >= 4 && parts[0] == "api" && parts[1] == "collections" && parts[3] == "records" {
		if collection, err := app.FindCachedCollectionByNameOrId(parts[2]); err == nil {
			name = collection.Name
		}
	}
	for i := range candidates {
		r := &candidates[i]
		if len(r.Parts) != len(parts) {
			continue
		}
		matched := true
		for index, part := range r.Parts {
			switch {
			case part == parts[index]:
			case parameter.MatchString(part) && parts[index] != "":
			case index == 2 && name != "" && strings.EqualFold(part, name):
			default:
				matched = false
			}
			if !matched {
				break
			}
		}
		if matched {
			return r
		}
	}
	return nil
}

func jsonContent(raw string) bool {
	media, params, err := mime.ParseMediaType(raw)
	// Base's body binder accepts lowercase application/json. Do not interpret a
	// body differently from the handler it is being checked for.
	return err == nil && strings.HasPrefix(raw, "application/json") && media == "application/json" && (params["charset"] == "" || strings.EqualFold(params["charset"], "utf-8"))
}

func checkBody(app core.App, target *url.URL, r *rule, raw []byte) string {
	var body any
	if len(raw) == 0 && !r.Required {
		return ""
	}
	if err := exactDecode(raw, &body); err != nil {
		return "invalid_json"
	}
	// Collection handlers accept aliases like "quantity+" that transform
	// an otherwise absent property. Do not let the modifier syntax bypass
	// validation of a declared field. Use canonical JSON field names instead.
	if values, ok := body.(map[string]any); ok && len(r.Shape.Properties) > 0 {
		parts := strings.Split(target.EscapedPath(), "/")
		if len(parts) >= 5 && parts[1] == "api" && parts[2] == "collections" && parts[4] == "records" {
			collectionKey, _ := url.PathUnescape(parts[3])
			if c, err := app.FindCachedCollectionByNameOrId(collectionKey); err == nil {
				for key := range values {
					for _, f := range c.Fields {
						if key == f.GetName() || r.Shape.Properties[f.GetName()] == nil {
							continue
						}
						if sf, ok := f.(core.SetterFinder); ok && sf.FindSetter(key) != nil {
							return "use_canonical_field_names"
						}
					}
				}
			}
		}
	}
	return r.Shape.check(body, 0)
}

type replayBody struct {
	io.Reader
	io.Closer
}

func readForCheck(e *core.RequestEvent, r *rule, audit bool) (string, func()) {
	noop := func() {}
	req := e.Request
	if req.Body == nil || req.ContentLength == 0 {
		if r.Required {
			return "body_required", noop
		}
		return "", noop
	}
	if !jsonContent(req.Header.Get("Content-Type")) || (req.Header.Get("Content-Encoding") != "" && req.Header.Get("Content-Encoding") != "identity") {
		return "json_content_type", noop
	}
	if req.ContentLength > maxBody {
		return "body_too_large", noop
	}
	original := req.Body
	raw, err := io.ReadAll(io.LimitReader(original, maxBody+1))
	// Fully read bodies can be replayed exactly, including in custom handlers and
	// where the record binder reads the body more than once.
	if len(raw) <= maxBody && err == nil {
		body := &router.RereadableReadCloser{ReadCloser: io.NopCloser(bytes.NewReader(raw))}
		req.Body = body
		return checkBody(e.App, req.URL, r, raw), func() { _ = body.Close() }
	}
	if audit {
		// With an unknown-length oversized body preserve both the consumed prefix
		// and the unread tail. Do not rewind a partial read (the router drops it).
		if err == nil {
			body := &router.RereadableReadCloser{ReadCloser: replayBody{io.MultiReader(bytes.NewReader(raw), original), original}}
			req.Body = body
			return "body_too_large", func() { _ = body.Close() }
		}
		return "body_unreadable", noop
	}
	if len(raw) > maxBody {
		return "body_too_large", noop
	}
	return "body_unreadable", noop
}

func (s *state) count(e *core.RequestEvent, r *rule, code string) bool {
	s.checks.Add(1)
	if code == "" {
		return false
	}
	n := s.violations.Add(1)
	if s.Mode == "enforce" {
		s.blocked.Add(1)
	}
	if n == 1 || n%100 == 0 {
		e.App.Logger().Warn("API contract violation", "contractPath", r.Path, "method", r.Method, "reason", code, "mode", s.Mode, "violations", n)
	}
	return s.Mode == "enforce"
}

func rejection(e *core.RequestEvent, code string) error {
	status := http.StatusBadRequest
	if code == "body_too_large" {
		status = http.StatusRequestEntityTooLarge
	}
	if code == "json_content_type" {
		status = http.StatusUnsupportedMediaType
	}
	return e.Error(status, "Request does not match the approved API contract ("+code+").", nil)
}

func (p *service) guard(e *core.RequestEvent) error {
	s := p.current.Load()
	if s == nil || s.Mode == "off" {
		return e.Next()
	}
	r := s.match(e.App, e.Request.Method, e.Request.URL)
	if r == nil {
		return e.Next()
	}
	code, closeBody := readForCheck(e, r, s.Mode == "report")
	defer closeBody()
	if s.count(e, r, code) {
		return rejection(e, code)
	}
	return e.Next()
}

func (p *service) internalRequest(app core.App, e *core.RequestEvent, ir *core.InternalRequest, ctx string) error {
	// OAuth2 can synthesize a record as an internal server effect, with no user
	// request body. Its native auth and record validation remain in force.
	if ctx == core.RequestInfoContextOAuth2 {
		return nil
	}
	s := p.current.Load()
	if s == nil || s.Mode == "off" {
		return nil
	}
	target, err := url.ParseRequestURI(ir.URL)
	if err != nil {
		return nil
	}
	r := s.match(app, ir.Method, target)
	if r == nil {
		return nil
	}
	code := ""
	if ctx == core.RequestInfoContextBatch && !jsonContent(e.Request.Header.Get("Content-Type")) {
		code = "json_content_type"
	} else if ir.Body == nil && r.Required {
		code = "body_required"
	} else if ir.Body != nil {
		raw, err := json.Marshal(ir.Body)
		switch {
		case err != nil:
			code = "invalid_json"
		case len(raw) > maxBody:
			code = "body_too_large"
		default:
			code = checkBody(app, target, r, raw)
		}
	}
	if s.count(e, r, code) {
		return rejection(e, code)
	}
	return nil
}
