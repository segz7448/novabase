package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/agentpolicy"
	"github.com/segz7448/novabase/plugins/apikeys"
	"github.com/segz7448/novabase/plugins/broadcast"
	"github.com/segz7448/novabase/plugins/functions"
	"github.com/segz7448/novabase/plugins/queues"
	"github.com/segz7448/novabase/plugins/sandbox"
)

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	write       bool
	run         func(app core.App, key *apikeys.Key, args map[string]any) (any, error)
}

func obj(required []string, props map[string]any) map[string]any {
	m := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

var str = map[string]any{"type": "string"}

func handle(app core.App, key *apikeys.Key, body []byte) any {
	var req rpcReq
	if err := json.Unmarshal(body, &req); err != nil {
		return rpcResp{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcErr{-32700, "parse error"}}
	}
	notification := len(req.ID) == 0
	reply := func(result any) any {
		if notification {
			return nil
		}
		return rpcResp{JSONRPC: "2.0", ID: req.ID, Result: result}
	}
	fail := func(code int, msg string) any {
		if notification {
			return nil
		}
		return rpcResp{JSONRPC: "2.0", ID: req.ID, Error: &rpcErr{code, msg}}
	}
	if !key.Has("mcp:read") && !key.Has("mcp:write") {
		return fail(-32001, "this API key does not have the mcp:read scope")
	}
	switch req.Method {
	case "initialize":
		return reply(map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "novabase", "version": "1.0"},
			"instructions":    "NovaBase backend. Use list_collections first, then get_collection_schema before writing records.",
		})
	case "ping":
		return reply(map[string]any{})
	case "notifications/initialized", "notifications/cancelled":
		return nil
	case "tools/list":
		list := []tool{}
		for _, t := range tools() {
			if t.write && !key.Has("mcp:write") {
				continue
			}
			list = append(list, t)
		}
		return reply(map[string]any{"tools": list})
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return fail(-32602, "invalid params")
		}
		for _, t := range tools() {
			if t.Name != p.Name {
				continue
			}
			if t.write && !key.Has("mcp:write") {
				return reply(textResult("this API key does not have the mcp:write scope", true))
			}
			if p.Arguments == nil {
				p.Arguments = map[string]any{}
			}
			if d := agentpolicy.Gate(app, key.ID, key.Name, key.Policy, t.Name, p.Arguments, t.write); d.Effect != "allow" {
				return reply(textResult(d.Message, true))
			}
			res, err := safeRun(t, app, key, p.Arguments)
			if err != nil {
				return reply(textResult(err.Error(), true))
			}
			b, _ := json.MarshalIndent(res, "", "  ")
			return reply(textResult(string(b), false))
		}
		return fail(-32602, "unknown tool "+p.Name)
	}
	return fail(-32601, "method not found: "+req.Method)
}

func safeRun(t tool, app core.App, key *apikeys.Key, args map[string]any) (res any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("tool crashed: %v", r)
		}
	}()
	return t.run(app, key, args)
}

func textResult(text string, isErr bool) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isErr}
}

func argStr(a map[string]any, k string) string {
	v, _ := a[k].(string)
	return v
}

func argInt(a map[string]any, k string, def int) int {
	if v, ok := a[k].(float64); ok {
		return int(v)
	}
	return def
}

// col resolves a collection the key may use. Internal collections are never exposed.
func col(app core.App, key *apikeys.Key, name string) (*core.Collection, error) {
	if name == "" {
		return nil, fmt.Errorf("collection is required")
	}
	if strings.HasPrefix(name, "_") || !key.CanCollection(name) {
		return nil, fmt.Errorf("collection %q is not available to this API key", name)
	}
	c, err := app.FindCollectionByNameOrId(name)
	if err != nil || c.System {
		return nil, fmt.Errorf("collection %q not found", name)
	}
	return c, nil
}

func tools() []tool {
	return []tool{
		{Name: "list_collections", Description: "List the collections this key can use, with type and field names.",
			InputSchema: obj(nil, map[string]any{}),
			run: func(app core.App, key *apikeys.Key, a map[string]any) (any, error) {
				all, err := app.FindAllCollections()
				if err != nil {
					return nil, err
				}
				out := []map[string]any{}
				for _, c := range all {
					if strings.HasPrefix(c.Name, "_") || c.System || !key.CanCollection(c.Name) {
						continue
					}
					names := []string{}
					for _, f := range c.Fields {
						if !f.GetHidden() {
							names = append(names, f.GetName())
						}
					}
					out = append(out, map[string]any{"name": c.Name, "type": c.Type, "fields": names})
				}
				return out, nil
			}},
		{Name: "get_collection_schema", Description: "Get the full field definitions of a collection.",
			InputSchema: obj([]string{"collection"}, map[string]any{"collection": str}),
			run: func(app core.App, key *apikeys.Key, a map[string]any) (any, error) {
				c, err := col(app, key, argStr(a, "collection"))
				if err != nil {
					return nil, err
				}
				fields := []any{}
				for _, f := range c.Fields {
					if f.GetHidden() {
						continue
					}
					b, _ := json.Marshal(f)
					var m map[string]any
					_ = json.Unmarshal(b, &m)
					fields = append(fields, m)
				}
				return map[string]any{"name": c.Name, "type": c.Type, "fields": fields}, nil
			}},
		{Name: "list_records", Description: "List records with an optional NovaBase filter (for example title ~ 'hello' && public = true), sort (-created) and page size (max 200).",
			InputSchema: obj([]string{"collection"}, map[string]any{"collection": str, "filter": str, "sort": str,
				"limit": map[string]any{"type": "integer"}, "page": map[string]any{"type": "integer"}}),
			run: func(app core.App, key *apikeys.Key, a map[string]any) (any, error) {
				c, err := col(app, key, argStr(a, "collection"))
				if err != nil {
					return nil, err
				}
				limit := argInt(a, "limit", 20)
				if limit < 1 || limit > 200 {
					limit = 20
				}
				page := argInt(a, "page", 1)
				if page < 1 {
					page = 1
				}
				filter := argStr(a, "filter")
				if filter == "" {
					filter = "1=1"
				}
				recs, err := app.FindRecordsByFilter(c, filter, argStr(a, "sort"), limit, (page-1)*limit)
				if err != nil {
					return nil, err
				}
				items := make([]any, 0, len(recs))
				for _, r := range recs {
					items = append(items, r.PublicExport())
				}
				return map[string]any{"page": page, "items": items}, nil
			}},
		{Name: "get_record", Description: "Get one record by id.",
			InputSchema: obj([]string{"collection", "id"}, map[string]any{"collection": str, "id": str}),
			run: func(app core.App, key *apikeys.Key, a map[string]any) (any, error) {
				c, err := col(app, key, argStr(a, "collection"))
				if err != nil {
					return nil, err
				}
				r, err := app.FindRecordById(c, argStr(a, "id"))
				if err != nil {
					return nil, fmt.Errorf("record not found")
				}
				return r.PublicExport(), nil
			}},
		{Name: "create_record", Description: "Create a record. data is an object of field values.", write: true,
			InputSchema: obj([]string{"collection", "data"}, map[string]any{"collection": str, "data": map[string]any{"type": "object"}}),
			run: func(app core.App, key *apikeys.Key, a map[string]any) (any, error) {
				c, err := col(app, key, argStr(a, "collection"))
				if err != nil {
					return nil, err
				}
				data, _ := a["data"].(map[string]any)
				r := core.NewRecord(c)
				r.Load(data)
				if err := app.Save(r); err != nil {
					return nil, err
				}
				return r.PublicExport(), nil
			}},
		{Name: "update_record", Description: "Update fields of a record.", write: true,
			InputSchema: obj([]string{"collection", "id", "data"}, map[string]any{"collection": str, "id": str, "data": map[string]any{"type": "object"}}),
			run: func(app core.App, key *apikeys.Key, a map[string]any) (any, error) {
				c, err := col(app, key, argStr(a, "collection"))
				if err != nil {
					return nil, err
				}
				r, err := app.FindRecordById(c, argStr(a, "id"))
				if err != nil {
					return nil, fmt.Errorf("record not found")
				}
				data, _ := a["data"].(map[string]any)
				r.Load(data)
				if err := app.Save(r); err != nil {
					return nil, err
				}
				return r.PublicExport(), nil
			}},
		{Name: "run_command", Description: "Run a command in an OS sandbox (no network by default, read-only system, time, memory and CPU limits). Needs the sandbox scope on the API key.", write: true,
			InputSchema: obj([]string{"argv"}, map[string]any{"argv": map[string]any{"type": "array", "items": str}, "timeout": map[string]any{"type": "integer"}, "network": map[string]any{"type": "boolean"}, "files": map[string]any{"type": "object"}}),
			run: func(app core.App, key *apikeys.Key, a map[string]any) (any, error) {
				if key == nil || !key.Has("sandbox") {
					return nil, fmt.Errorf("this API key does not have the sandbox scope")
				}
				var req sandbox.Request
				b, _ := json.Marshal(a)
				if err := json.Unmarshal(b, &req); err != nil {
					return nil, err
				}
				return sandbox.Run(context.Background(), req)
			}},
		{Name: "delete_record", Description: "Delete a record by id.", write: true,
			InputSchema: obj([]string{"collection", "id"}, map[string]any{"collection": str, "id": str}),
			run: func(app core.App, key *apikeys.Key, a map[string]any) (any, error) {
				c, err := col(app, key, argStr(a, "collection"))
				if err != nil {
					return nil, err
				}
				r, err := app.FindRecordById(c, argStr(a, "id"))
				if err != nil {
					return nil, fmt.Errorf("record not found")
				}
				if err := app.Delete(r); err != nil {
					return nil, err
				}
				return map[string]any{"deleted": true}, nil
			}},
		{Name: "count_records", Description: "Count records, optionally with a filter.",
			InputSchema: obj([]string{"collection"}, map[string]any{"collection": str, "filter": str}),
			run: func(app core.App, key *apikeys.Key, a map[string]any) (any, error) {
				c, err := col(app, key, argStr(a, "collection"))
				if err != nil {
					return nil, err
				}
				if f := argStr(a, "filter"); f != "" {
					recs, err := app.FindRecordsByFilter(c, f, "", 0, 0)
					return map[string]any{"count": len(recs)}, err
				}
				var n int
				if err := app.RecordQuery(c).Select("count(*)").Row(&n); err != nil {
					return nil, err
				}
				return map[string]any{"count": n}, nil
			}},
		{Name: "enqueue_job", Description: "Add a job to a queue.", write: true,
			InputSchema: obj([]string{"queue"}, map[string]any{"queue": str, "payload": map[string]any{}, "delay_seconds": map[string]any{"type": "number"}}),
			run: func(app core.App, key *apikeys.Key, a map[string]any) (any, error) {
				r, err := queues.Enqueue(app, argStr(a, "queue"), a["payload"], queues.Options{Delay: durSec(a["delay_seconds"])})
				if err != nil {
					return nil, err
				}
				return map[string]any{"id": r.Id, "status": r.GetString("status")}, nil
			}},
		{Name: "publish_message", Description: "Publish a message to a broadcast channel.", write: true,
			InputSchema: obj([]string{"channel"}, map[string]any{"channel": str, "event": str, "payload": map[string]any{}}),
			run: func(app core.App, key *apikeys.Key, a map[string]any) (any, error) {
				ev := argStr(a, "event")
				if ev == "" {
					ev = "message"
				}
				if err := broadcast.Publish(app, argStr(a, "channel"), ev, a["payload"], "mcp:"+key.Name); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true}, nil
			}},
		{Name: "call_function", Description: "Run a NovaFunction with a JSON body and return its result.", write: true,
			InputSchema: obj([]string{"name"}, map[string]any{"name": str, "body": map[string]any{}}),
			run: func(app core.App, key *apikeys.Key, a map[string]any) (any, error) {
				return functions.Invoke(app, argStr(a, "name"), a["body"])
			}},
	}
}

func durSec(v any) time.Duration {
	f, _ := v.(float64)
	return time.Duration(f * float64(time.Second))
}
