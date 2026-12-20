// Package functions runs your own JavaScript endpoints inside NovaBase.
//
// Put a file such as pb_functions/hello.js next to the data directory and call
// it at /api/novabase/fn/hello. The file is the body of a function that gets
// one argument, ctx, and returns the response:
//
//	// @auth user
//	return { greeting: "hi " + (ctx.auth ? ctx.auth.email : "stranger") };
//
// Supported header comments (first lines of the file):
//
//	// @auth none|user|superuser   who may call it (default superuser)
//	// @timeout 5                  seconds before the run is interrupted (default 10, max 120)
//	// @methods GET,POST           allowed methods (default all)
//	// @secrets API_KEY,DB_PASS    stored encrypted secrets exposed in ctx.secrets (see secrets.go)
//	// @egress api.example.com,*.corp.io   hosts $http.send may reach (default unrestricted, "none" blocks all)
//
// ctx has: method, path, query, headers, params, body (parsed JSON, or text),
// auth (the authenticated record or null) and secrets (the NB_FN_* environment
// variables, with the prefix removed).
//
// The return value is sent as JSON. To control the status or headers return
// {status: 201, headers: {...}, body: ...}.
//
// Functions run in a fresh goja VM with the same trusted-code bindings as pb_hooks.
// @egress governs $http.send, not OS commands or other trusted bindings. Files are re-read
// when they change, no restart is needed.
package functions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
	"github.com/dop251/goja_nodejs/buffer"
	"github.com/dop251/goja_nodejs/console"
	"github.com/dop251/goja_nodejs/process"
	"github.com/dop251/goja_nodejs/require"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/jsvm"
	"github.com/segz7448/novabase/plugins/requesttrace"
)

// Config is the plugin configuration.
type Config struct {
	// Dir is the folder with the .js files (default: pb_functions next to the data dir).
	Dir string
	// DirVar optionally points at a string that is read lazily (for CLI flags parsed after registration).
	DirVar *string
	// MaxBody is the largest accepted request body in bytes (default 5MB).
	MaxBody int64
}

var nameRegex = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

type fn struct {
	prog     *goja.Program
	mod      time.Time
	auth     string
	timeout  time.Duration
	methods  map[string]bool
	egress   []string // nil means unrestricted
	secrets  []string // stored secrets this function may read
	loadedAt time.Time
}

type plugin struct {
	app    core.App
	cfg    Config
	mu     sync.Mutex
	cache  map[string]*fn
	newVM  func() *goja.Runtime
	secret map[string]string
}

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App, cfg Config) {
	if err := Register(app, cfg); err != nil {
		panic(err)
	}
}

// Register registers the functions plugin.
func Register(app core.App, cfg Config) error {
	if cfg.MaxBody <= 0 {
		cfg.MaxBody = 5 << 20
	}
	p := &plugin{app: app, cfg: cfg, cache: map[string]*fn{}, secret: map[string]string{}}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "NB_FN_") {
			k, v, _ := strings.Cut(kv, "=")
			p.secret[strings.TrimPrefix(k, "NB_FN_")] = v
		}
	}
	instances.Store(app, p)
	registry := new(require.Registry)
	p.newVM = func() *goja.Runtime {
		vm := goja.New()
		registry.Enable(vm)
		console.Enable(vm)
		process.Enable(vm)
		buffer.Enable(vm)
		jsvm.BindCore(vm)
		jsvm.BindDbx(vm)
		jsvm.BindSecurity(vm)
		jsvm.BindOS(vm)
		jsvm.BindFilepath(vm)
		jsvm.BindFilesystem(vm)
		jsvm.BindForms(vm)
		jsvm.BindMails(vm)
		jsvm.BindApis(vm)
		vm.Set("$app", app)
		return vm
	}

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
			e.Router.Route(m, "/api/novabase/fn/{name}", p.call)
		}
		if err := p.ensureSecrets(); err != nil {
			return err
		}
		p.bindSecretRoutes(e)
		e.Router.GET("/api/novabase/functions", p.list).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})
	return nil
}

func (p *plugin) dir() string {
	if p.cfg.DirVar != nil && *p.cfg.DirVar != "" {
		return *p.cfg.DirVar
	}
	if p.cfg.Dir != "" {
		return p.cfg.Dir
	}
	return filepath.Join(filepath.Dir(p.app.DataDir()), "pb_functions")
}

var headerRe = regexp.MustCompile(`^//\s*@(\w+)\s+(.+?)\s*$`)

func (p *plugin) load(name string) (*fn, error) {
	path := filepath.Join(p.dir(), name+".js")
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if f, ok := p.cache[name]; ok && f.mod.Equal(st.ModTime()) {
		return f, nil
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f := &fn{mod: st.ModTime(), auth: "superuser", timeout: 10 * time.Second, loadedAt: time.Now()}
	for _, line := range strings.Split(string(src), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		m := headerRe.FindStringSubmatch(line)
		if m == nil {
			if strings.HasPrefix(line, "//") {
				continue
			}
			break
		}
		switch m[1] {
		case "auth":
			switch m[2] {
			case "none", "user", "superuser":
				f.auth = m[2]
			}
		case "timeout":
			if n, err := strconv.Atoi(m[2]); err == nil && n > 0 {
				if n > 120 {
					n = 120
				}
				f.timeout = time.Duration(n) * time.Second
			}
		case "secrets":
			f.secrets = parseNames(m[2])
		case "egress":
			f.egress = []string{}
			for _, x := range strings.Split(m[2], ",") {
				if x = strings.ToLower(strings.TrimSpace(x)); x != "" && x != "none" {
					f.egress = append(f.egress, x)
				}
			}
		case "methods":
			f.methods = map[string]bool{}
			for _, x := range strings.Split(m[2], ",") {
				f.methods[strings.ToUpper(strings.TrimSpace(x))] = true
			}
		}
	}
	f.prog, err = goja.Compile(name+".js", "(function(ctx){\n"+string(src)+"\n})", false)
	if err != nil {
		return nil, fmt.Errorf("compile error: %w", err)
	}
	p.cache[name] = f
	return f, nil
}

func (p *plugin) list(e *core.RequestEvent) error {
	entries, _ := os.ReadDir(p.dir())
	out := []map[string]any{}
	for _, en := range entries {
		if en.IsDir() || !strings.HasSuffix(en.Name(), ".js") {
			continue
		}
		name := strings.TrimSuffix(en.Name(), ".js")
		if !nameRegex.MatchString(name) {
			continue
		}
		item := map[string]any{"name": name, "url": "/api/novabase/fn/" + name}
		if f, err := p.load(name); err != nil {
			item["error"] = err.Error()
		} else {
			item["auth"] = f.auth
			item["timeout"] = f.timeout.Seconds()
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["name"].(string) < out[j]["name"].(string) })
	return e.JSON(http.StatusOK, map[string]any{"functions": out})
}

// run executes the function with the given ctx and returns its raw result.
func (p *plugin) run(f *fn, execution context.Context, ctx map[string]any) (result any, err error) {
	execution, cancel := context.WithTimeout(execution, f.timeout)
	defer cancel()
	// A new realm keeps the per-invocation client and credentials from being
	// retained in globals or closures and reused by another function.
	vm := p.newVM()
	jsvm.BindHTTPWithClient(vm, execution, egressClient(f.egress, http.DefaultTransport))
	if requesttrace.TokenFrom(execution).Trace != "" {
		// Scope writes to the active trace without changing the base app.
		vm.Set("$app", &traceApp{App: p.app, ctx: context.WithoutCancel(execution)})
	}
	if err := execution.Err(); err != nil {
		return nil, err
	}
	interrupted := make(chan struct{})
	stop := context.AfterFunc(execution, func() {
		vm.Interrupt("function execution canceled or timed out")
		close(interrupted)
	})
	defer func() {
		// Do not let an already-running callback interrupt the next VM user.
		if !stop() {
			<-interrupted
		}
		vm.ClearInterrupt()
	}()

	err = func() (rerr error) {
		defer func() {
			if r := recover(); r != nil {
				rerr = fmt.Errorf("%v", r)
			}
		}()
		fv, err := vm.RunProgram(f.prog)
		if err != nil {
			return err
		}
		callable, ok := goja.AssertFunction(fv)
		if !ok {
			return errors.New("invalid function")
		}
		v, err := callable(goja.Undefined(), vm.ToValue(ctx))
		if err != nil {
			return err
		}
		// support async functions / promises by running pending jobs
		if pr, ok := v.Export().(*goja.Promise); ok {
			switch pr.State() {
			case goja.PromiseStateRejected:
				return fmt.Errorf("%v", pr.Result().Export())
			case goja.PromiseStatePending:
				return errors.New("promises that never settle synchronously are not supported")
			}
			v = pr.Result()
		}
		if v != nil && !goja.IsUndefined(v) && !goja.IsNull(v) {
			result = v.Export()
		}
		return nil
	}()
	return result, err
}

var instances sync.Map // core.App -> *plugin

// Invoke runs a NovaFunction from Go code (for example a queue worker) as the
// system, skipping the @auth check. body is exposed as ctx.body.
func Invoke(app core.App, name string, body any) (any, error) {
	return invoke(context.Background(), app, name, body, false)
}

// InvokeChecked additionally rejects explicit non-success HTTP status returns.
func InvokeChecked(app core.App, name string, body any) (any, error) {
	return invoke(context.Background(), app, name, body, true)
}

// InvokeWithContext associates a queue execution with its parent trace, when sampled.
func InvokeWithContext(ctx context.Context, app core.App, name string, body any) (any, error) {
	return invoke(ctx, app, name, body, false)
}

func invoke(execution context.Context, app core.App, name string, body any, checked bool) (any, error) {
	v, ok := instances.Load(app)
	if !ok {
		return nil, errors.New("functions plugin is not registered")
	}
	p := v.(*plugin)
	if !nameRegex.MatchString(name) {
		return nil, errors.New("invalid function name")
	}
	f, err := p.load(name)
	if err != nil {
		return nil, err
	}
	ctx := map[string]any{"method": "POST", "path": "/api/novabase/fn/" + name, "query": map[string]any{}, "headers": map[string]string{}, "body": body, "auth": nil, "secrets": p.secretsFor(f), "system": true}
	execution, stop := requesttrace.Start(execution, "function", 0)
	status := 200
	defer func() { stop(status) }()
	res, err := p.run(f, execution, ctx)
	if err != nil {
		status = 500
	}
	if m, ok := res.(map[string]any); ok {
		if reported, exists := m["status"]; exists {
			var code int64
			switch v := reported.(type) {
			case int64:
				code = v
			case int:
				code = int64(v)
			case float64:
				code = int64(v)
			}
			if err == nil && code >= 100 && code <= 599 {
				status = int(code)
			}
			if checked && (code < 200 || code >= 300) {
				return nil, errors.New("function returned a non-success status")
			}
		}
		if _, has := m["body"]; has {
			res = m["body"]
		}
	}
	return res, err
}

func (p *plugin) call(e *core.RequestEvent) error {
	name := e.Request.PathValue("name")
	if !nameRegex.MatchString(name) {
		return e.NotFoundError("", nil)
	}
	f, err := p.load(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return e.NotFoundError("Function not found.", nil)
		}
		return e.InternalServerError("Function failed to load: "+err.Error(), nil)
	}
	if f.methods != nil && !f.methods[e.Request.Method] {
		return e.JSON(http.StatusMethodNotAllowed, map[string]any{"status": 405, "message": "Method not allowed.", "data": map[string]any{}})
	}
	switch f.auth {
	case "user":
		if e.Auth == nil {
			return e.UnauthorizedError("The request requires valid record authorization token.", nil)
		}
	case "superuser":
		if !e.HasSuperuserAuth() {
			return e.ForbiddenError("The request requires superuser authorization.", nil)
		}
	}

	raw, err := io.ReadAll(io.LimitReader(e.Request.Body, p.cfg.MaxBody+1))
	if err != nil {
		return e.BadRequestError("", err)
	}
	if int64(len(raw)) > p.cfg.MaxBody {
		return e.JSON(http.StatusRequestEntityTooLarge, map[string]any{"status": 413, "message": "Request body too large.", "data": map[string]any{}})
	}
	var body any = string(raw)
	if len(raw) > 0 {
		var parsed any
		if json.Unmarshal(raw, &parsed) == nil {
			body = parsed
		}
	}
	headers := map[string]string{}
	for k, v := range e.Request.Header {
		lk := strings.ToLower(k)
		if lk == "authorization" || lk == "cookie" || lk == "x-api-key" {
			continue
		}
		headers[lk] = strings.Join(v, ",")
	}
	query := map[string]any{}
	for k, v := range e.Request.URL.Query() {
		if len(v) == 1 {
			query[k] = v[0]
		} else {
			query[k] = v
		}
	}

	var auth any
	if e.Auth != nil {
		pub := e.Auth.PublicExport()
		pub["collectionName"] = e.Auth.Collection().Name
		pub["email"] = e.Auth.Email()
		auth = pub
	}
	ctx := map[string]any{
		"method":  e.Request.Method,
		"path":    e.Request.URL.Path,
		"query":   query,
		"headers": headers,
		"body":    body,
		"auth":    auth,
		"secrets": p.secretsFor(f),
	}

	started := time.Now()
	execution, stop := requesttrace.Start(e.Request.Context(), "function", 0)
	traceStatus := 500
	defer func() { stop(traceStatus) }()
	result, err := p.run(f, execution, ctx)
	took := time.Since(started)
	e.Response.Header().Set("X-NovaBase-Fn-Time", took.Round(time.Millisecond).String())
	if err != nil {
		// JavaScript exceptions and nested HTTP errors may contain secrets,
		// including URLs. Neither the response nor persistent logs needs them.
		p.app.Logger().Error("function failed", "function", name)
		return e.JSON(http.StatusInternalServerError, map[string]any{"status": 500, "message": "Function execution failed.", "data": map[string]any{}})
	}

	status := http.StatusOK
	if m, ok := result.(map[string]any); ok {
		if st, ok := m["status"]; ok {
			if _, hasBody := m["body"]; hasBody || len(m) <= 2 {
				switch n := st.(type) {
				case int64:
					status = int(n)
				case float64:
					status = int(n)
				}
				if h, ok := m["headers"].(map[string]any); ok {
					for k, v := range h {
						if !strings.EqualFold(k, requesttrace.Header) {
							e.Response.Header().Set(k, fmt.Sprint(v))
						}
					}
				}
				result = m["body"]
			}
		}
	}
	if status < 100 || status > 599 {
		status = http.StatusOK
	}
	if result == nil {
		traceStatus = http.StatusNoContent
		return e.NoContent(http.StatusNoContent)
	}
	traceStatus = status
	return e.JSON(status, result)
}

// egressAllowed reports whether a parsed URL targets an allowed HTTP(S)
// hostname. Entries are exact hostnames or "*.suffix" wildcards; ports are
// ignored for destination checks but included in the redirect origin check.
func egressAllowed(allowed []string, u *url.URL) error {
	if u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return errors.New("egress blocked: expected an HTTP(S) URL without credentials")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	for _, entry := range allowed {
		entry = strings.TrimSuffix(strings.ToLower(entry), ".")
		if entry == host || (strings.HasPrefix(entry, "*.") && len(host) > len(entry)-1 && strings.HasSuffix(host, entry[1:])) {
			return nil
		}
	}
	return errors.New("egress blocked: destination is not in this function's @egress allowlist")
}

type egressTransport struct {
	allowed []string
	base    http.RoundTripper
}

func (t egressTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	// Every hop must pass the check, immediately before its network request.
	if err := egressAllowed(t.allowed, r.URL); err != nil {
		return nil, err
	}
	if (r.Host != "" && !strings.EqualFold(r.Host, r.URL.Host)) || r.Header.Get("Host") != "" {
		return nil, errors.New("egress blocked: an overridden Host is not permitted")
	}
	return t.base.RoundTrip(r)
}

func egressClient(allowed []string, base http.RoundTripper) *http.Client {
	if allowed == nil {
		return http.DefaultClient
	}
	return &http.Client{
		Transport: egressTransport{allowed: allowed, base: base},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("egress blocked: stopped after 10 redirects")
			}
			if err := egressAllowed(allowed, req.URL); err != nil {
				return err
			}
			origin := via[0].URL
			port := func(u *url.URL) string {
				if p := u.Port(); p != "" {
					return p
				}
				if u.Scheme == "https" {
					return "443"
				}
				return "80"
			}
			// Do not forward secrets or bodies to another origin, even if it
			// may be called explicitly under the function's allowlist.
			if origin.Scheme != req.URL.Scheme || !strings.EqualFold(origin.Hostname(), req.URL.Hostname()) || port(origin) != port(req.URL) {
				return errors.New("egress blocked: cross-origin redirects are not permitted")
			}
			return nil
		},
	}
}

// traceApp preserves the application API while passing the function span through
// direct synchronous record writes performed by an existing JavaScript function.
type traceApp struct {
	core.App
	ctx context.Context
}

func (a *traceApp) Save(m core.Model) error { return a.App.SaveWithContext(a.ctx, m) }
func (a *traceApp) SaveNoValidate(m core.Model) error {
	return a.App.SaveNoValidateWithContext(a.ctx, m)
}
func (a *traceApp) Delete(m core.Model) error { return a.App.DeleteWithContext(a.ctx, m) }
func (a *traceApp) RunInTransaction(f func(core.App) error) error {
	return a.App.RunInTransaction(func(tx core.App) error { return f(&traceApp{App: tx, ctx: a.ctx}) })
}
