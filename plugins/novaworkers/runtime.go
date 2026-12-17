package novaworkers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dop251/goja"
	"github.com/segz7448/novabase/core"
)

const (
	executionTime        = 250 * time.Millisecond
	maxBindingOperations = 32
	maxBindingIO         = 512 << 10
)

var (
	timedOut  = errors.New("worker deadline exceeded")
	badOutput = errors.New("invalid worker response")
	programs  = struct {
		sync.Mutex
		items map[string]*goja.Program
	}{items: make(map[string]*goja.Program)}
)

func compileSource(source string) (*goja.Program, error) {
	// Only JS values are passed: no CommonJS require, browser/Node globals,
	// Go objects, host filesystem, network, database handle, or $app.
	return goja.Compile("worker.js", `(function (input, env, state, entry) {
		const module = {exports:Object.create(null)};
		(function (module, exports) { "use strict";
`+source+`
		})(module, module.exports);
		const fn = module.exports[entry];
		if (typeof fn !== 'function') throw new TypeError('Missing handler');
		return fn(input, env, state);
	})`, true)
}

func programFor(release releaseRow) (*goja.Program, error) {
	programs.Lock()
	defer programs.Unlock()
	if program := programs.items[release.SHA256]; program != nil {
		return program, nil
	}
	program, err := compileSource(release.Source)
	if err != nil {
		return nil, err
	}
	// Bound the memory held by compiled but idle scripts.
	if len(programs.items) >= 32 {
		clear(programs.items)
	}
	programs.items[release.SHA256] = program
	return program, nil
}

type invocation struct {
	ctx       context.Context
	app       core.App
	worker    string
	rt        *goja.Runtime
	parse     goja.Callable
	stringify goja.Callable
	ops       int
	used      int
	fault     error
	writable  bool
}

func (i *invocation) fail(err error) {
	// Even if application JS catches this, a failed binding aborts the call
	// and rolls back already-issued binding writes.
	if i.fault == nil {
		i.fault = err
	}
	panic(i.rt.NewTypeError("Worker binding failed."))
}

func (i *invocation) budget(n int) {
	i.used += n
	if i.used > maxBindingIO || i.ops > maxBindingOperations {
		i.fail(quota)
	}
	if err := i.ctx.Err(); err != nil {
		i.fail(timedOut)
	}
}

func (i *invocation) jsonValue(raw string) (goja.Value, error) {
	return i.parse(goja.Undefined(), i.rt.ToValue(raw))
}

func (i *invocation) serialize(value goja.Value, maxSize int) (string, error) {
	v, err := i.stringify(goja.Undefined(), value)
	if err != nil {
		return "", err
	}
	if goja.IsUndefined(v) {
		return "", badOutput
	}
	s := v.String()
	if len(s) > maxSize {
		return "", badOutput
	}
	return s, nil
}

func execute(ctx context.Context, app core.App, worker workerRow, release releaseRow, entry string, payload any, state string, writable bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, executionTime)
	defer cancel()
	program, err := programFor(release)
	if err != nil {
		return nil, err
	}
	rt := goja.New()
	rt.SetMaxCallStackSize(256)
	stop := context.AfterFunc(ctx, func() { rt.Interrupt(timedOut) })
	defer stop()
	jsJSON := rt.Get("JSON").ToObject(rt)
	parse, _ := goja.AssertFunction(jsJSON.Get("parse"))
	stringify, _ := goja.AssertFunction(jsJSON.Get("stringify"))
	i := &invocation{ctx: ctx, app: app, worker: worker.Name, rt: rt, parse: parse, stringify: stringify, writable: writable}
	root, err := rt.RunProgram(program)
	if err != nil {
		return nil, err
	}
	fn, ok := goja.AssertFunction(root)
	if !ok {
		return nil, badOutput
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	input, err := i.jsonValue(string(raw))
	if err != nil {
		return nil, err
	}
	stateValue, err := i.jsonValue(state)
	if err != nil {
		return nil, err
	}
	env := rt.NewObject()
	if err := env.SetPrototype(nil); err != nil {
		return nil, err
	}
	for _, binding := range worker.Config.Bindings {
		if err := env.Set(binding.Name, i.binding(binding)); err != nil {
			return nil, err
		}
	}
	result, err := fn(goja.Undefined(), input, env, stateValue, rt.ToValue(entry))
	if i.fault != nil {
		return nil, i.fault
	}
	if err != nil {
		return nil, err
	}
	out, err := i.serialize(result, maxResponse)
	if i.fault != nil {
		return nil, i.fault
	}
	if ctx.Err() != nil {
		return nil, timedOut
	}
	return []byte(out), err
}

func authIdentity(e *core.RequestEvent) any {
	if e.Auth == nil || e.Auth.IsSuperuser() {
		return nil
	}
	return map[string]string{"collectionId": e.Auth.Collection().Id, "id": e.Auth.Id}
}

func trafficSubject(e *core.RequestEvent) string {
	if e.Auth != nil && !e.Auth.IsSuperuser() {
		return "auth:" + e.Auth.Collection().Id + ":" + e.Auth.Id
	}
	// Optional opaque client identifier only selects a cohort, never authorizes.
	if id := e.Request.Header.Get("X-Nova-Client"); commandIDRE.MatchString(id) {
		return "client:" + id
	}
	ip, _, err := net.SplitHostPort(e.Request.RemoteAddr)
	if err == nil {
		return "ip:" + ip
	}
	return "ip:" + e.Request.RemoteAddr
}

func (p *plugin) slot(e *core.RequestEvent) (func(), error) {
	select {
	case p.slots <- struct{}{}:
		return func() { <-p.slots }, nil
	default:
		e.Response.Header().Set("Retry-After", "1")
		return nil, e.Error(http.StatusServiceUnavailable, "Worker capacity reached. Retry shortly.", nil)
	}
}

func (p *plugin) serveWorker(e *core.RequestEvent) error {
	uncached(e)
	// Workers cannot serve browser-executable HTML from the Studio origin.
	e.Response.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	e.Response.Header().Set("X-Content-Type-Options", "nosniff")
	ctx := e.Request.Context()
	name, tail := e.Request.PathValue("worker"), e.Request.PathValue("path")
	path := "/" + tail
	method := e.Request.Method
	if !nameRE.MatchString(name) || !validPath(path, false) {
		return e.NotFoundError("Worker route not found.", nil)
	}
	worker, err := lookup(ctx, e.App, name)
	if err != nil {
		return lookupError(e, err)
	}
	allowed := func(w workerRow) bool {
		return w.Primary > 0 && w.Config.allow(e) && w.Config.allowsRoute(method, path)
	}
	if !allowed(worker) {
		return e.NotFoundError("Worker route not found.", nil)
	}
	if len(e.Request.URL.RawQuery) > 8192 {
		return e.Error(http.StatusRequestURITooLong, "Worker query exceeds 8 KiB.", nil)
	}
	body, err := io.ReadAll(e.Request.Body)
	if err != nil {
		return e.Error(http.StatusRequestEntityTooLarge, "Worker request body exceeds 128 KiB or could not be read.", nil)
	}
	if !utf8.Valid(body) {
		return e.BadRequestError("Worker request bodies must be UTF-8.", nil)
	}
	var reqBody any = string(body)
	contentType, _, _ := mime.ParseMediaType(e.Request.Header.Get("Content-Type"))
	if contentType == "application/json" || strings.HasSuffix(contentType, "+json") {
		if !json.Valid(body) {
			return e.BadRequestError("Invalid JSON request body.", nil)
		}
		reqBody = json.RawMessage(body)
	}
	req := map[string]any{"method": method, "path": path, "query": e.Request.URL.Query(), "body": reqBody, "contentType": contentType, "auth": authIdentity(e)}
	releaseSlot, err := p.slot(e)
	if err != nil {
		return err
	}
	defer releaseSlot()
	subject := trafficSubject(e)
	var response httpOutput
	var version int
	invoked := false
	invoke := func(app core.App) error {
		version = worker.chooseRelease(subject)
		release, err := lookupRelease(ctx, app, name, version)
		if err != nil {
			return err
		}
		invoked = true
		data, err := execute(ctx, app, worker, release, "fetch", req, "null", method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions)
		if err != nil {
			return err
		}
		return parseHTTPOutput(data, &response)
	}
	if len(worker.Config.Bindings) == 0 {
		err = invoke(e.App)
	} else {
		err = e.App.RunInTransaction(func(tx core.App) error {
			worker, err = lookup(ctx, tx, name)
			if err != nil {
				return err
			}
			if !allowed(worker) {
				return e.NotFoundError("Worker route not found.", nil)
			}
			return invoke(tx)
		})
	}
	if invoked {
		p.meters.record(name, version, err, response.Status)
	}
	if err != nil {
		return executionError(e, name, version, err)
	}
	e.Response.Header().Set("X-Nova-Worker-Version", strconv.Itoa(version))
	if response.Status == 204 || response.Status == 205 || response.Status == 304 {
		return e.NoContent(response.Status)
	}
	return e.Blob(response.Status, "application/json; charset=utf-8", response.Body)
}

type httpOutput struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

func parseHTTPOutput(data []byte, out *httpOutput) error {
	if err := json.Unmarshal(data, out); err != nil || out.Status < 200 || out.Status > 599 {
		return badOutput
	}
	if len(out.Body) == 0 {
		out.Body = json.RawMessage("null")
	}
	return nil
}

func executionError(e *core.RequestEvent, name string, version int, err error) error {
	// Worker-thrown data can include app data. Do not echo it or log it.
	if isTimeout(err) {
		return e.Error(http.StatusGatewayTimeout, "Worker execution timed out.", nil)
	}
	if errors.Is(err, quota) {
		return e.Error(http.StatusTooManyRequests, "Worker resource limit reached.", nil)
	}
	var api interface {
		Error() string
		RawData() any
	}
	if errors.As(err, &api) {
		return err
	}
	if errors.Is(err, sql.ErrNoRows) {
		return lookupError(e, err)
	}
	e.App.Logger().Warn("Worker invocation failed", "worker", name, "version", version, "errorKind", fmt.Sprintf("%T", err))
	return e.InternalServerError("Worker invocation failed.", nil)
}
