// Package agentpolicy limits what an AI agent can do with its API key.
//
// A key may carry a "policy" (JSON) that is checked on every MCP tool call:
//
//	{
//	  "default": "allow" | "deny",          // when no rule matches (default allow)
//	  "max_calls_per_hour": 200,            // optional hard cap on tool calls per key
//	  "rules": [                            // first match wins
//	    {"tools": ["delete_record"], "collections": ["orders"], "effect": "approve"},
//	    {"tools": ["create_record", "update_record"], "collections": ["notes"], "effect": "allow"},
//	    {"tools": ["*"], "effect": "deny"}
//	  ]
//	}
//
// tools accepts exact names or path.Match patterns ("*_record"). collections is
// optional, empty means any. Effects:
//
//	allow    run the call
//	deny     refuse the call
//	approve  refuse the call and create a pending request in _nb_approvals. A
//	         superuser approves or denies it at /api/novabase/approvals/{id}/approve
//	         (or /deny). Once approved, the agent repeats the identical call
//	         (same tool and arguments) and it runs once.
//
// Decisions other than a plain allowed read are written to the audit log, which
// is hash chained (see plugins/audit).
package agentpolicy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/audit"
)

const ApprovalsCollection = "_nb_approvals"

type Rule struct {
	Tools       []string `json:"tools"`
	Collections []string `json:"collections"`
	Effect      string   `json:"effect"`
}

type Policy struct {
	Default         string `json:"default"`
	MaxCallsPerHour int    `json:"max_calls_per_hour"`
	Rules           []Rule `json:"rules"`
}

// Parse validates a policy. Empty input means no policy (nil, nil).
func Parse(raw string) (*Policy, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || raw == "{}" {
		return nil, nil
	}
	p := &Policy{}
	if err := json.Unmarshal([]byte(raw), p); err != nil {
		return nil, err
	}
	switch p.Default {
	case "", "allow", "deny":
	default:
		return nil, fmt.Errorf("default must be allow or deny")
	}
	if p.MaxCallsPerHour < 0 {
		return nil, fmt.Errorf("max_calls_per_hour cannot be negative")
	}
	for i, r := range p.Rules {
		if len(r.Tools) == 0 {
			return nil, fmt.Errorf("rule %d: tools is required", i+1)
		}
		for _, t := range r.Tools {
			if _, err := path.Match(t, "x"); err != nil {
				return nil, fmt.Errorf("rule %d: bad pattern %q", i+1, t)
			}
		}
		switch r.Effect {
		case "allow", "deny", "approve":
		default:
			return nil, fmt.Errorf("rule %d: effect must be allow, deny or approve", i+1)
		}
	}
	return p, nil
}

// Decision is the outcome of checking one tool call.
type Decision struct {
	Effect     string // allow, deny, pending
	Message    string
	Rule       int // 1-based matching rule, 0 for the default
	ApprovalID string
}

func (r Rule) matches(tool, collection string) bool {
	ok := false
	for _, t := range r.Tools {
		if m, _ := path.Match(t, tool); m {
			ok = true
			break
		}
	}
	if !ok {
		return false
	}
	if len(r.Collections) == 0 {
		return true
	}
	for _, c := range r.Collections {
		if c == collection {
			return true
		}
	}
	return false
}

// Evaluate returns the effect (allow, deny, approve) and the matching rule number.
func (p *Policy) Evaluate(tool, collection string) (string, int) {
	for i, r := range p.Rules {
		if r.matches(tool, collection) {
			return r.Effect, i + 1
		}
	}
	if p.Default == "deny" {
		return "deny", 0
	}
	return "allow", 0
}

var (
	mu    sync.Mutex
	calls = map[string][]time.Time{}
)

func underCap(keyID string, limit int) bool {
	mu.Lock()
	defer mu.Unlock()
	cut := time.Now().Add(-time.Hour)
	kept := calls[keyID][:0]
	for _, t := range calls[keyID] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= limit {
		calls[keyID] = kept
		return false
	}
	calls[keyID] = append(kept, time.Now())
	return true
}

func argsHash(args map[string]any) string {
	b, _ := json.Marshal(args)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Gate checks one tool call against the key's policy, records the decision and,
// for effect approve, manages the approval request. rawPolicy empty means allow.
func Gate(app core.App, keyID, keyName, rawPolicy, tool string, args map[string]any, write bool) Decision {
	pol, err := Parse(rawPolicy)
	if err != nil {
		return Decision{Effect: "deny", Message: "the key's policy is invalid: " + err.Error()}
	}
	if pol == nil {
		return Decision{Effect: "allow"}
	}
	collection, _ := args["collection"].(string)
	d := decide(app, pol, keyID, tool, collection, args)
	if d.Effect != "allow" || write {
		diff := map[string]any{"tool": tool, "collection": collection, "decision": d.Effect, "rule": d.Rule, "key": keyName}
		if d.ApprovalID != "" {
			diff["approval"] = d.ApprovalID
		}
		audit.Write(app, "create", "_agent_policy", keyID, "key:"+keyID, "apikey", "", diff)
	}
	return d
}

func decide(app core.App, pol *Policy, keyID string, tool, collection string, args map[string]any) Decision {
	if pol.MaxCallsPerHour > 0 && !underCap(keyID, pol.MaxCallsPerHour) {
		return Decision{Effect: "deny", Message: fmt.Sprintf("policy: this key is limited to %d tool calls per hour", pol.MaxCallsPerHour)}
	}
	effect, rule := pol.Evaluate(tool, collection)
	switch effect {
	case "allow":
		return Decision{Effect: "allow", Rule: rule}
	case "deny":
		return Decision{Effect: "deny", Rule: rule, Message: "policy: this key may not call " + tool + scope(collection)}
	}
	// approve
	h := argsHash(args)
	recs, _ := app.FindRecordsByFilter(ApprovalsCollection, "key_id = {:k} && tool = {:t} && args_hash = {:h} && status != 'used'", "-created", 5, 0,
		map[string]any{"k": keyID, "t": tool, "h": h})
	for _, r := range recs {
		switch r.GetString("status") {
		case "approved":
			r.Set("status", "used")
			_ = app.Save(r)
			return Decision{Effect: "allow", Rule: rule, ApprovalID: r.Id}
		case "denied":
			return Decision{Effect: "deny", Rule: rule, ApprovalID: r.Id, Message: "policy: a human denied this exact call (approval " + r.Id + ")"}
		case "pending":
			return Decision{Effect: "pending", Rule: rule, ApprovalID: r.Id, Message: "policy: waiting for human approval " + r.Id + ", repeat the identical call once it is approved"}
		}
	}
	col, err := app.FindCachedCollectionByNameOrId(ApprovalsCollection)
	if err != nil {
		return Decision{Effect: "deny", Rule: rule, Message: "policy: approvals are unavailable"}
	}
	r := core.NewRecord(col)
	r.Set("key_id", keyID)
	r.Set("tool", tool)
	r.Set("collection", collection)
	r.Set("args", args)
	r.Set("args_hash", h)
	r.Set("status", "pending")
	if err := app.Save(r); err != nil {
		return Decision{Effect: "deny", Rule: rule, Message: "policy: could not create the approval request"}
	}
	return Decision{Effect: "pending", Rule: rule, ApprovalID: r.Id, Message: "policy: this call needs human approval, request " + r.Id + " was created, repeat the identical call once it is approved"}
}

func scope(c string) string {
	if c == "" {
		return ""
	}
	return " on " + c
}

// Register creates the approvals collection and its superuser endpoints.
func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if _, err := e.App.FindCollectionByNameOrId(ApprovalsCollection); err == nil {
			return nil
		}
		c := core.NewBaseCollection(ApprovalsCollection)
		c.System = true
		c.Fields.Add(
			&core.TextField{Name: "key_id"},
			&core.TextField{Name: "tool"},
			&core.TextField{Name: "collection"},
			&core.JSONField{Name: "args", MaxSize: 1 << 20},
			&core.TextField{Name: "args_hash"},
			&core.TextField{Name: "status"},
			&core.TextField{Name: "decided_by"},
			&core.AutodateField{Name: "created", OnCreate: true},
			&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
		)
		c.AddIndex("idx_nb_approvals_lookup", false, "key_id, tool, args_hash", "")
		return e.App.Save(c)
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		g := e.Router.Group("/api/novabase/approvals").Bind(apis.RequireSuperuserAuth())
		g.GET("", func(re *core.RequestEvent) error {
			filter, params := "", map[string]any{}
			if s := re.Request.URL.Query().Get("status"); s != "" {
				filter, params["s"] = "status = {:s}", s
			}
			recs, err := re.App.FindRecordsByFilter(ApprovalsCollection, filter, "-created", 100, 0, params)
			if err != nil {
				return re.InternalServerError("", err)
			}
			items := make([]map[string]any, 0, len(recs))
			for _, r := range recs {
				items = append(items, r.PublicExport())
			}
			return re.JSON(200, map[string]any{"items": items})
		})
		decide := func(status string) func(*core.RequestEvent) error {
			return func(re *core.RequestEvent) error {
				r, err := re.App.FindRecordById(ApprovalsCollection, re.Request.PathValue("id"))
				if err != nil {
					return re.NotFoundError("", nil)
				}
				if r.GetString("status") != "pending" {
					return re.BadRequestError("This request is already "+r.GetString("status")+".", nil)
				}
				r.Set("status", status)
				r.Set("decided_by", re.Auth.Id)
				if err := re.App.Save(r); err != nil {
					return re.InternalServerError("", err)
				}
				audit.Write(re.App, "update", "_agent_policy", r.GetString("key_id"), re.Auth.Id, "_superusers", re.RealIP(),
					map[string]any{"approval": r.Id, "tool": r.GetString("tool"), "decision": status})
				return re.JSON(200, r.PublicExport())
			}
		}
		g.POST("/{id}/approve", decide("approved"))
		g.POST("/{id}/deny", decide("denied"))
		return e.Next()
	})
}
