// Package aiproxy adds a server-side proxy for OpenAI-compatible chat APIs.
//
// Clients call NovaBase and never see the provider key. A provider is a record
// in _nb_ai_providers:
//
//	name               short name used in requests
//	base_url           for example https://api.x.ai/v1 or http://127.0.0.1:11434/v1 (Ollama)
//	key_env            name of the environment variable that holds the API key (may be empty for local models)
//	default_model      used when the request has no model
//	allowed_models     optional comma separated allowlist, empty means any
//	allow_users        let signed-in app users call it (API keys need the "ai" scope, superusers always can)
//	daily_token_limit  tokens per caller per UTC day, 0 means no limit
//	enabled
//
// Call it with
//
//	POST /api/novabase/ai/chat   {"provider":"name","model":"...","messages":[...],"stream":false}
//
// The body is forwarded to {base_url}/chat/completions and the answer returned
// as is, streaming included. Rate limits are the calling API key's own limits.
// Every call is written to _nb_ai_usage and to the audit log with the caller,
// model, token counts, latency and status, never the prompt text.
package aiproxy

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/apikeys"
	"github.com/segz7448/novabase/plugins/audit"
)

const (
	ProvidersCollection = "_nb_ai_providers"
	UsageCollection     = "_nb_ai_usage"
	TracesCollection    = "_nb_ai_traces"
	maxBody             = 4 << 20
)

type plugin struct {
	app     core.App
	client  *http.Client
	answers answerCache
}

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App) {
	p := &plugin{app: app, client: &http.Client{
		Timeout:       5 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	app.OnRecordValidate(ProvidersCollection).BindFunc(func(e *core.RecordEvent) error {
		if _, err := chatURL(e.Record.GetString("base_url")); err != nil {
			return err
		}
		if _, err := ParseGuardrails(e.Record.GetString("guardrails")); err != nil {
			return fmt.Errorf("guardrails: %w", err)
		}
		return e.Next()
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if err := p.ensureCollections(); err != nil {
			return err
		}
		e.Router.POST("/api/novabase/ai/chat", p.chat)
		e.Router.GET("/api/novabase/ai/traces", p.traces).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})
}

func (p *plugin) ensureCollections() error {
	if _, err := p.app.FindCollectionByNameOrId(ProvidersCollection); err != nil {
		c := core.NewBaseCollection(ProvidersCollection)
		c.System = true
		c.Fields.Add(
			&core.TextField{Name: "name", Required: true},
			&core.URLField{Name: "base_url", Required: true},
			&core.TextField{Name: "key_env"},
			&core.TextField{Name: "default_model"},
			&core.TextField{Name: "allowed_models"},
			&core.BoolField{Name: "allow_users"},
			&core.NumberField{Name: "daily_token_limit", OnlyInt: true},
			&core.JSONField{Name: "guardrails", MaxSize: 64 << 10},
			&core.NumberField{Name: "cache_ttl", OnlyInt: true}, // seconds, 0 = off
			&core.BoolField{Name: "enabled"},
		)
		c.AddIndex("idx_nb_ai_providers_name", true, "name", "")
		if err := p.app.Save(c); err != nil {
			return err
		}
	}
	if c, err := p.app.FindCollectionByNameOrId(ProvidersCollection); err == nil && (c.Fields.GetByName("guardrails") == nil || c.Fields.GetByName("cache_ttl") == nil) {
		if c.Fields.GetByName("guardrails") == nil {
			c.Fields.Add(&core.JSONField{Name: "guardrails", MaxSize: 64 << 10})
		}
		if c.Fields.GetByName("cache_ttl") == nil {
			c.Fields.Add(&core.NumberField{Name: "cache_ttl", OnlyInt: true})
		}
		if err := p.app.Save(c); err != nil {
			return err
		}
	}
	if _, err := p.app.FindCollectionByNameOrId(TracesCollection); err != nil {
		c := core.NewBaseCollection(TracesCollection)
		c.System = true
		c.Fields.Add(
			&core.TextField{Name: "provider"},
			&core.TextField{Name: "model"},
			&core.TextField{Name: "caller"},
			&core.TextField{Name: "stage"},
			&core.TextField{Name: "action"},
			&core.JSONField{Name: "rules", MaxSize: 64 << 10},
			&core.JSONField{Name: "counts", MaxSize: 64 << 10},
			&core.NumberField{Name: "chars", OnlyInt: true},
			&core.NumberField{Name: "ms", OnlyInt: true},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		c.AddIndex("idx_nb_ai_traces_created", false, "created", "")
		if err := p.app.Save(c); err != nil {
			return err
		}
	}
	if _, err := p.app.FindCollectionByNameOrId(UsageCollection); err != nil {
		c := core.NewBaseCollection(UsageCollection)
		c.System = true
		c.Fields.Add(
			&core.TextField{Name: "provider"},
			&core.TextField{Name: "model"},
			&core.TextField{Name: "caller"},
			&core.NumberField{Name: "prompt_tokens", OnlyInt: true},
			&core.NumberField{Name: "completion_tokens", OnlyInt: true},
			&core.NumberField{Name: "ms", OnlyInt: true},
			&core.NumberField{Name: "status", OnlyInt: true},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		c.AddIndex("idx_nb_ai_usage_caller", false, "caller, created", "")
		if err := p.app.Save(c); err != nil {
			return err
		}
	}
	return nil
}

func chatURL(base string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("provider base URL must be an absolute HTTP(S) URL without credentials, query or fragment")
	}
	return u.JoinPath("chat", "completions").String(), nil
}

func (p *plugin) chat(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	// who is calling
	caller, callerKind := "", ""
	key := apikeys.FromRequest(e)
	super := e.HasSuperuserAuth()
	switch {
	case super:
		caller, callerKind = "superuser:"+e.Auth.Id, "superuser"
	case key != nil:
		if !key.Has("ai") {
			return e.ForbiddenError("This API key does not have the ai scope.", nil)
		}
		caller, callerKind = "key:"+key.ID, "key"
	case e.Auth != nil:
		caller, callerKind = "user:"+e.Auth.Collection().Id+":"+e.Auth.Id, "user"
	default:
		return e.UnauthorizedError("Sign in or send an API key with the ai scope.", nil)
	}

	raw, err := io.ReadAll(io.LimitReader(e.Request.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return e.BadRequestError("Request body is missing or too large.", nil)
	}
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return e.BadRequestError("Body must be a JSON object.", nil)
	}
	if _, ok := body["messages"]; !ok {
		return e.BadRequestError("messages is required.", nil)
	}

	name, _ := body["provider"].(string)
	delete(body, "provider")
	var prov *core.Record
	if name != "" {
		prov, err = p.app.FindFirstRecordByData(ProvidersCollection, "name", name)
	} else {
		var all []*core.Record
		all, err = p.app.FindRecordsByFilter(ProvidersCollection, "enabled = true", "name", 1, 0)
		if len(all) > 0 {
			prov = all[0]
		} else if err == nil {
			err = http.ErrNoCookie
		}
	}
	if err != nil || prov == nil || !prov.GetBool("enabled") {
		return e.NotFoundError("Unknown or disabled provider.", nil)
	}
	if callerKind == "user" && !prov.GetBool("allow_users") {
		return e.ForbiddenError("This provider is not open to app users.", nil)
	}

	model, _ := body["model"].(string)
	if model == "" {
		model = prov.GetString("default_model")
		if model == "" {
			return e.BadRequestError("model is required (provider has no default).", nil)
		}
		body["model"] = model
	}
	if allow := strings.TrimSpace(prov.GetString("allowed_models")); allow != "" {
		ok := false
		for _, m := range strings.Split(allow, ",") {
			if strings.TrimSpace(m) == model {
				ok = true
			}
		}
		if !ok {
			return e.ForbiddenError("Model not allowed for this provider.", nil)
		}
	}

	// guardrails
	gr, gerr := ParseGuardrails(prov.GetString("guardrails"))
	if gerr != nil {
		return e.InternalServerError("Provider guardrails are invalid: "+gerr.Error(), nil)
	}
	verdict := gr.CheckInput(body)
	gstart := time.Now()
	if gr != nil && verdict.Action != "pass" {
		p.trace(prov, model, caller, "input", verdict, time.Since(gstart))
	}
	if verdict.Action == "blocked" {
		p.record(e, prov, model, caller, callerKind, 0, 0, 0, http.StatusUnprocessableEntity)
		return apiErr(e, http.StatusUnprocessableEntity, "Blocked by guardrails: "+verdict.Message)
	}

	// daily token budget per caller
	if lim := prov.GetInt("daily_token_limit"); lim > 0 {
		day := time.Now().UTC().Format("2006-01-02")
		var used int64
		_ = p.app.DB().NewQuery(`SELECT COALESCE(SUM(prompt_tokens+completion_tokens),0) FROM ` + UsageCollection +
			` WHERE caller={:c} AND provider={:p} AND created >= {:d}`).
			Bind(dbx.Params{"c": caller, "p": prov.GetString("name"), "d": day + " 00:00:00.000Z"}).Row(&used)
		if used >= int64(lim) {
			e.Response.Header().Set("Retry-After", "3600")
			return e.TooManyRequestsError("Daily token limit reached for this caller.", nil)
		}
	}

	stream := false
	if val, exists := body["stream"]; exists {
		var ok bool
		stream, ok = val.(bool)
		if !ok {
			return e.BadRequestError("stream must be a boolean.", nil)
		}
	}
	if stream && gr.hasOutputTripwires() {
		return e.BadRequestError("This provider requires a complete answer for output guardrails. Retry with stream=false.", nil)
	}

	// answer cache (opt in per provider with cache_ttl seconds). Only
	// non-streamed calls with temperature explicitly 0 are cached, because those
	// are the ones where the same prompt is expected to give the same answer.
	// Guardrails and the token budget above run on every call, hits included.
	cacheKey := ""
	if ttl := prov.GetInt("cache_ttl"); ttl > 0 && !stream {
		if t, ok := body["temperature"].(float64); ok && t == 0 {
			kb, _ := json.Marshal(body)
			sum := sha256.Sum256(append([]byte(prov.Id+"\x00"+callerKind+":"+caller+"\x00"), kb...))
			cacheKey = hex.EncodeToString(sum[:])
			if hit := p.answers.get(cacheKey); hit != nil {
				if err := p.checkOutput(e, gr, prov, model, caller, callerKind, hit, 0, 0, 0); err != nil {
					return err
				}
				e.Response.Header().Set("Content-Type", "application/json")
				e.Response.Header().Set("X-NovaBase-Cache", "hit")
				e.Response.WriteHeader(http.StatusOK)
				_, _ = e.Response.Write(hit)
				p.record(e, prov, model, caller, callerKind, 0, 0, 0, http.StatusOK)
				return nil
			}
		}
	}
	if stream {
		// ask for usage in the final chunk where the provider supports it
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	out, _ := json.Marshal(body)
	target, err := chatURL(prov.GetString("base_url"))
	if err != nil {
		return e.InternalServerError("The provider URL is invalid.", err)
	}
	req, err := http.NewRequestWithContext(e.Request.Context(), http.MethodPost, target, bytes.NewReader(out))
	if err != nil {
		return e.InternalServerError("The provider request could not be built.", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if env := prov.GetString("key_env"); env != "" {
		if k := os.Getenv(env); k != "" {
			req.Header.Set("Authorization", "Bearer "+k)
		} else {
			return e.InternalServerError("The provider key environment variable is not set on the server.", nil)
		}
	}

	start := time.Now()
	resp, err := p.client.Do(req)
	if err != nil {
		p.record(e, prov, model, caller, callerKind, 0, 0, time.Since(start), http.StatusBadGateway)
		return apiErr(e, http.StatusBadGateway, "Could not reach the provider.")
	}
	defer resp.Body.Close()

	var pt, ct int
	h := e.Response.Header()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		p.record(e, prov, model, caller, callerKind, 0, 0, time.Since(start), http.StatusBadGateway)
		return apiErr(e, http.StatusBadGateway, "Provider redirects are not supported. Update the provider base URL.")
	}

	if gr.hasOutputTripwires() && resp.StatusCode >= 400 {
		p.record(e, prov, model, caller, callerKind, 0, 0, time.Since(start), resp.StatusCode)
		return apiErr(e, resp.StatusCode, "The provider returned an error. Its body was withheld by the output policy.")
	}

	if stream && resp.StatusCode == 200 {
		h.Set("Content-Type", "text/event-stream; charset=utf-8")
		e.Response.WriteHeader(resp.StatusCode)
		fl, _ := e.Response.(http.Flusher)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			_, _ = e.Response.Write([]byte(line + "\n"))
			if fl != nil {
				fl.Flush()
			}
			if strings.HasPrefix(line, "data: {") {
				var chunk struct {
					Usage *struct {
						P int `json:"prompt_tokens"`
						C int `json:"completion_tokens"`
					} `json:"usage"`
				}
				if json.Unmarshal([]byte(line[6:]), &chunk) == nil && chunk.Usage != nil {
					pt, ct = chunk.Usage.P, chunk.Usage.C
				}
			}
		}
	} else {
		const maxAnswer = 32 << 20
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
		if err != nil || len(b) > maxAnswer || !json.Valid(b) {
			p.record(e, prov, model, caller, callerKind, 0, 0, time.Since(start), http.StatusBadGateway)
			return apiErr(e, http.StatusBadGateway, "Provider did not return a complete JSON response.")
		}
		var r struct {
			Usage struct {
				P int `json:"prompt_tokens"`
				C int `json:"completion_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(b, &r) == nil {
			pt, ct = r.Usage.P, r.Usage.C
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if err := p.checkOutput(e, gr, prov, model, caller, callerKind, b, pt, ct, time.Since(start)); err != nil {
				return err
			}
		}
		h.Set("Content-Type", "application/json")
		if cacheKey != "" && resp.StatusCode == 200 {
			p.answers.put(cacheKey, b, time.Duration(prov.GetInt("cache_ttl"))*time.Second)
			e.Response.Header().Set("X-NovaBase-Cache", "miss")
		}
		e.Response.WriteHeader(resp.StatusCode)
		_, _ = e.Response.Write(b)
	}
	p.record(e, prov, model, caller, callerKind, pt, ct, time.Since(start), resp.StatusCode)
	return nil
}

func (p *plugin) checkOutput(e *core.RequestEvent, gr *Guardrails, prov *core.Record, model, caller, kind string, body []byte, pt, ct int, d time.Duration) error {
	v, err := gr.checkAnswer(body)
	if err != nil {
		p.record(e, prov, model, caller, kind, pt, ct, d, http.StatusBadGateway)
		return e.Error(http.StatusBadGateway, "Provider answer could not be checked by output guardrails.", err)
	}
	if v != nil && v.Action != "pass" {
		p.trace(prov, model, caller, "output", v, d)
		if v.Action == "blocked" {
			p.record(e, prov, model, caller, kind, pt, ct, d, http.StatusUnprocessableEntity)
			return e.Error(http.StatusUnprocessableEntity, "Blocked by guardrails: "+v.Message, nil)
		}
	}
	return nil
}

func apiErr(e *core.RequestEvent, status int, msg string) error {
	return e.JSON(status, map[string]any{"status": status, "message": msg, "data": map[string]any{}})
}

func (p *plugin) record(e *core.RequestEvent, prov *core.Record, model, caller, kind string, pt, ct int, d time.Duration, status int) {
	col, err := p.app.FindCachedCollectionByNameOrId(UsageCollection)
	if err != nil {
		return
	}
	r := core.NewRecord(col)
	r.Set("provider", prov.GetString("name"))
	r.Set("model", model)
	r.Set("caller", caller)
	r.Set("prompt_tokens", pt)
	r.Set("completion_tokens", ct)
	r.Set("ms", d.Milliseconds())
	r.Set("status", status)
	if err := p.app.Save(r); err != nil {
		p.app.Logger().Error("aiproxy: failed to record usage", "error", err)
	}
	audit.Write(p.app, "create", "_ai:"+prov.GetString("name"), r.Id, caller, kind, e.RealIP(), map[string]any{
		"model": model, "prompt_tokens": pt, "completion_tokens": ct, "ms": d.Milliseconds(), "status": status,
	})
}

func (p *plugin) trace(prov *core.Record, model, caller, stage string, v *Verdict, d time.Duration) {
	col, err := p.app.FindCachedCollectionByNameOrId(TracesCollection)
	if err != nil {
		return
	}
	r := core.NewRecord(col)
	r.Set("provider", prov.GetString("name"))
	r.Set("model", model)
	r.Set("caller", caller)
	r.Set("stage", stage)
	r.Set("action", v.Action)
	r.Set("rules", v.Rules)
	r.Set("counts", v.Counts)
	r.Set("chars", v.Chars)
	r.Set("ms", d.Milliseconds())
	if err := p.app.Save(r); err != nil {
		p.app.Logger().Error("aiproxy: failed to save trace", "error", err)
	}
}

// traces returns recent guardrail traces and a summary (superusers only).
func (p *plugin) traces(e *core.RequestEvent) error {
	recs, err := p.app.FindRecordsByFilter(TracesCollection, "", "-created", 100, 0)
	if err != nil {
		return e.InternalServerError("", err)
	}
	items := make([]map[string]any, 0, len(recs))
	summary := map[string]int{}
	for _, r := range recs {
		summary[r.GetString("action")]++
		items = append(items, r.PublicExport())
	}
	return e.JSON(200, map[string]any{"summary": summary, "items": items})
}

// answerCache holds complete provider answers for a short time.
type answerCache struct {
	mu    sync.Mutex
	m     map[string]answer
	bytes int
}

type answer struct {
	body    []byte
	expires time.Time
}

const maxAnswerCacheBytes = 32 << 20
const maxCachedAnswerBytes = 1 << 20
const maxCachedAnswers = 2_000

func (c *answerCache) get(k string) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.m[k]
	if !ok {
		return nil
	}
	if time.Now().After(a.expires) {
		c.bytes -= len(a.body)
		delete(c.m, k)
		return nil
	}
	return a.body
}

func (c *answerCache) put(k string, b []byte, ttl time.Duration) {
	if len(b) > maxCachedAnswerBytes || ttl <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	previous, replacing := c.m[k]
	newSize := c.bytes - len(previous.body) + len(b)
	if c.m == nil || newSize > maxAnswerCacheBytes || (!replacing && len(c.m) >= maxCachedAnswers) {
		c.m = make(map[string]answer)
		newSize = len(b)
	}
	c.m[k] = answer{b, time.Now().Add(ttl)}
	c.bytes = newSize
}
