// Package agenthooks fires outgoing webhooks or AI agent calls whenever a
// record is created, updated or deleted.
//
// Hooks live in the "_nb_hooks" collection (superuser managed, so they show up
// in the admin UI). Every delivery attempt result is stored in
// "_nb_hook_deliveries". Deliveries run in the background with retries and
// carry an HMAC-SHA256 signature when the hook has a secret.
//
// A hook of kind "agent" also sends its prompt together with the changed record,
// so any HTTP-reachable AI agent can be told what to do with the change.
package agenthooks

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"github.com/segz7448/novabase/tools/eventrules"
	"github.com/segz7448/novabase/tools/hook"
)

const (
	HooksCollection      = "_nb_hooks"
	DeliveriesCollection = "_nb_hook_deliveries"
	SignatureHeader      = "X-NovaBase-Signature"
	EventHeader          = "X-NovaBase-Event"
)

// Config holds the plugin options.
type Config struct {
	// Client is used for deliveries (default: 10s timeout).
	Client *http.Client
	// Durable uses the registered SQLite queue for record hooks.
	Durable bool
	// Retries is the number of retries after the first attempt (default 3).
	Retries int
	// RetryDelay is the base delay, doubled per retry (default 1s).
	RetryDelay time.Duration
	// Sync delivers inline instead of in the background (used by tests).
	Sync bool
}

type plugin struct {
	app    core.App
	config Config
}

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App, config Config) {
	if err := Register(app, config); err != nil {
		panic(err)
	}
}

// Register registers the agent hooks plugin.
func Register(app core.App, config Config) error {
	if config.Client == nil {
		config.Client = core.OutboundHTTPClient(app, 10*time.Second)
	}
	if config.Retries <= 0 {
		config.Retries = 3
	}
	if config.RetryDelay <= 0 {
		config.RetryDelay = time.Second
	}
	p := &plugin{app: app, config: config}
	fieldcrypt.Register(app)

	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if err := p.ensureCollections(); err != nil {
			return err
		}
		for _, f := range []string{"secret", "headers"} {
			if err := fieldcrypt.EnrollRequired(e.App, HooksCollection, f); err != nil {
				return fmt.Errorf("protect webhook %s: %w", f, err)
			}
		}
		return nil
	})

	app.OnRecordValidate(HooksCollection).BindFunc(func(e *core.RecordEvent) error {
		if raw := strings.TrimSpace(e.Record.GetString("pattern")); raw != "" && raw != "null" {
			if err := eventrules.Validate([]byte(raw)); err != nil {
				return fmt.Errorf("pattern: %w", err)
			}
		}
		return e.Next()
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST("/api/novabase/rules/test", func(re *core.RequestEvent) error {
			var in struct {
				Pattern map[string]any `json:"pattern"`
				Event   map[string]any `json:"event"`
			}
			if err := re.BindBody(&in); err != nil || in.Pattern == nil || in.Event == nil {
				return re.BadRequestError("Body needs pattern and event objects.", nil)
			}
			raw, _ := json.Marshal(in.Pattern)
			if err := eventrules.Validate(raw); err != nil {
				return re.BadRequestError(err.Error(), nil)
			}
			return re.JSON(200, map[string]any{"match": eventrules.Match(in.Pattern, in.Event)})
		}).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})

	if config.Durable {
		return p.bindDurable()
	}

	for _, ev := range []struct {
		name string
		h    *hook.TaggedHook[*core.RecordEvent]
	}{
		{"create", app.OnRecordAfterCreateSuccess()},
		{"update", app.OnRecordAfterUpdateSuccess()},
		{"delete", app.OnRecordAfterDeleteSuccess()},
	} {
		name := ev.name
		ev.h.Bind(&hook.Handler[*core.RecordEvent]{
			Priority: 10000,
			Func: func(e *core.RecordEvent) error {
				p.dispatch(e, name)
				return e.Next()
			},
		})
	}
	return nil
}

func (p *plugin) ensureCollections() error {
	if _, err := p.app.FindCollectionByNameOrId(HooksCollection); err != nil {
		c := core.NewBaseCollection(HooksCollection)
		c.System = true
		c.Fields.Add(
			&core.TextField{Name: "name", Required: true},
			&core.SelectField{Name: "kind", Required: true, MaxSelect: 1, Values: []string{"webhook", "agent"}},
			&core.TextField{Name: "collection", Required: true}, // collection name or * for all
			&core.SelectField{Name: "events", Required: true, MaxSelect: 3, Values: []string{"create", "update", "delete"}},
			&core.URLField{Name: "url", Required: true},
			&core.TextField{Name: "prompt"},
			&core.TextField{Name: "secret", Hidden: true},
			&core.JSONField{Name: "headers", MaxSize: 64 << 10},
			&core.JSONField{Name: "pattern", MaxSize: 64 << 10}, // optional event rule, see tools/eventrules
			&core.BoolField{Name: "enabled"},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		if err := p.app.Save(c); err != nil {
			return err
		}
	}
	if c, err := p.app.FindCollectionByNameOrId(HooksCollection); err == nil && c.Fields.GetByName("pattern") == nil {
		c.Fields.Add(&core.JSONField{Name: "pattern", MaxSize: 64 << 10})
		if err := p.app.Save(c); err != nil {
			return err
		}
	}
	if _, err := p.app.FindCollectionByNameOrId(DeliveriesCollection); err != nil {
		c := core.NewBaseCollection(DeliveriesCollection)
		c.System = true
		c.Fields.Add(
			&core.TextField{Name: "hook", Required: true},
			&core.TextField{Name: "event"},
			&core.TextField{Name: "collection"},
			&core.TextField{Name: "record"},
			&core.BoolField{Name: "success"},
			&core.NumberField{Name: "status", OnlyInt: true},
			&core.NumberField{Name: "attempts", OnlyInt: true},
			&core.TextField{Name: "error"},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		c.AddIndex("idx_nb_hook_deliveries_hook", false, "hook, created", "")
		if err := p.app.Save(c); err != nil {
			return err
		}
	}
	return nil
}

// Payload is the JSON body sent to the target.
type Payload struct {
	Event      string         `json:"event"`
	Kind       string         `json:"kind"`
	Hook       string         `json:"hook"`
	Collection string         `json:"collection"`
	Record     map[string]any `json:"record"`
	Prompt     string         `json:"prompt,omitempty"`
	Timestamp  string         `json:"timestamp"`
}

// Sign returns the signature header value for body.
func Sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func (p *plugin) matched(e *core.RecordEvent, event string, consume func(*core.Record, Payload) error) error {
	col := e.Record.Collection()
	if strings.HasPrefix(col.Name, "_nb_") {
		return nil
	}
	protected, err := fieldcrypt.ProtectedFields(e.App, col.Name)
	if err != nil {
		return err
	}
	webhookExport := func(rec *core.Record) map[string]any {
		data := rec.PublicExport()
		for name := range protected {
			delete(data, name)
		}
		return data
	}
	hooks, err := e.App.FindRecordsByFilter(HooksCollection, "enabled = true", "", 0, 0)
	if err != nil {
		return err
	}
	for _, h := range hooks {
		target := h.GetString("collection")
		if target != "*" && target != col.Name && target != col.Id {
			continue
		}
		if !contains(h.GetStringSlice("events"), event) {
			continue
		}
		if raw := strings.TrimSpace(h.GetString("pattern")); raw != "" && raw != "null" {
			doc := map[string]any{"event": event, "collection": col.Name, "record": webhookExport(e.Record)}
			if event == "update" {
				doc["old"] = webhookExport(e.Record.Original())
			}
			b, _ := json.Marshal(doc)
			if !eventrules.MatchJSON([]byte(raw), b) {
				continue
			}
		}
		pl := Payload{
			Event:      event,
			Kind:       h.GetString("kind"),
			Hook:       h.GetString("name"),
			Collection: col.Name,
			Record:     webhookExport(e.Record),
			Timestamp:  time.Now().UTC().Format(time.RFC3339),
		}
		if pl.Kind == "agent" {
			pl.Prompt = h.GetString("prompt")
		}
		if err := consume(h, pl); err != nil {
			return err
		}
	}
	return nil
}

func (p *plugin) dispatch(e *core.RecordEvent, event string) {
	_ = p.matched(e, event, func(h *core.Record, pl Payload) error {
		if p.config.Sync {
			p.deliver(h, pl, e.Record.Id)
		} else {
			go p.deliver(h, pl, e.Record.Id)
		}
		return nil
	})
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func (p *plugin) deliver(h *core.Record, pl Payload, recordID string) {
	body, _ := json.Marshal(pl)
	secret := h.GetString("secret")
	var extra map[string]string
	_ = json.Unmarshal([]byte(h.GetString("headers")), &extra)

	var (
		status   int
		lastErr  string
		attempts int
		ok       bool
	)
	delay := p.config.RetryDelay
	for attempts = 1; attempts <= p.config.Retries+1; attempts++ {
		status, lastErr = p.post(h.GetString("url"), body, secret, pl.Event, extra)
		if lastErr == "" {
			ok = true
			break
		}
		if attempts <= p.config.Retries {
			time.Sleep(delay)
			delay *= 2
		}
	}
	if attempts > p.config.Retries+1 {
		attempts = p.config.Retries + 1
	}

	col, err := p.app.FindCachedCollectionByNameOrId(DeliveriesCollection)
	if err != nil {
		return
	}
	rec := core.NewRecord(col)
	rec.Set("hook", h.Id)
	rec.Set("event", pl.Event)
	rec.Set("collection", pl.Collection)
	rec.Set("record", recordID)
	rec.Set("success", ok)
	rec.Set("status", status)
	rec.Set("attempts", attempts)
	rec.Set("error", lastErr)
	if err := p.app.Save(rec); err != nil {
		p.app.Logger().Error("agenthooks: failed to store delivery", "error", err)
	}
}

func (p *plugin) post(url string, body []byte, secret, event string, extra map[string]string) (int, string) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, "invalid hook destination"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "NovaBase-Hooks/1")
	req.Header.Set(EventHeader, event)
	if secret != "" {
		req.Header.Set(SignatureHeader, Sign(secret, body))
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	client := *p.config.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return 0, "hook request failed"
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return res.StatusCode, fmt.Sprintf("target returned HTTP %d", res.StatusCode)
	}
	return res.StatusCode, ""
}
