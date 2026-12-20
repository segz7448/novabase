package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/tools/router"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/agentpolicy"
	"github.com/segz7448/novabase/plugins/apikeys"
)

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	write       bool
	run         func(e *core.RequestEvent, key *apikeys.Key, args map[string]any) (any, error)
}

func obj(required []string, props map[string]any) map[string]any {
	m := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

var str = map[string]any{"type": "string"}

func handle(e *core.RequestEvent, key *apikeys.Key, body []byte) any {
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
	if key == nil || !slices.Contains(key.Scopes, "mcp:read") {
		return fail(-32001, "this API key does not have the mcp:read scope")
	}
	if e.Auth == nil || e.Auth.IsSuperuser() || len(key.Collections) == 0 {
		return fail(-32001, "MCP requires an allowlisted API key and a non-superuser auth record")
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
			if t.write && !slices.Contains(key.Scopes, "mcp:write") {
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
			if t.write && !slices.Contains(key.Scopes, "mcp:write") {
				return reply(textResult("this API key does not have the mcp:write scope", true))
			}
			if p.Arguments == nil {
				p.Arguments = map[string]any{}
			}
			if name := argStr(p.Arguments, "collection"); name != "" {
				collection, err := col(e.App, key, name)
				if err != nil {
					return reply(textResult("collection is not available to this API key", true))
				}
				p.Arguments["collection"] = collection.Name
			}
			if d := agentpolicy.Gate(e.App, key.ID, key.Name, key.Policy, t.Name, p.Arguments, t.write); d.Effect != "allow" {
				return reply(textResult(d.Message, true))
			}
			res, err := safeRun(t, e, key, p.Arguments)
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

func safeRun(t tool, e *core.RequestEvent, key *apikeys.Key, args map[string]any) (res any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.New("record operation failed")
		}
	}()
	return t.run(e, key, args)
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
	c, err := app.FindCollectionByNameOrId(name)
	if err != nil || c.System || strings.HasPrefix(c.Name, "_") || !key.CanCollection(c.Name) {
		return nil, fmt.Errorf("collection %q not found", name)
	}
	return c, nil
}

func tools() []tool {
	return []tool{
		{Name: "list_collections", Description: "List the collections this key can use, with type and field names.",
			InputSchema: obj(nil, map[string]any{}),
			run: func(e *core.RequestEvent, key *apikeys.Key, a map[string]any) (any, error) {
				all, err := e.App.FindAllCollections()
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
			run: func(e *core.RequestEvent, key *apikeys.Key, a map[string]any) (any, error) {
				c, err := col(e.App, key, argStr(a, "collection"))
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
		{Name: "list_records", Description: "List records visible to the signed-in user by collection rule.",
			InputSchema: obj([]string{"collection"}, map[string]any{"collection": str, "filter": str, "sort": str,
				"limit": map[string]any{"type": "integer"}, "page": map[string]any{"type": "integer"}}), run: recordTool(http.MethodGet, false, false)},
		{Name: "get_record", Description: "Get one record by id.",
			InputSchema: obj([]string{"collection", "id"}, map[string]any{"collection": str, "id": str}), run: recordTool(http.MethodGet, true, false)},
		{Name: "create_record", Description: "Create a record. data is an object of field values.", write: true,
			InputSchema: obj([]string{"collection", "data"}, map[string]any{"collection": str, "data": map[string]any{"type": "object"}}), run: recordTool(http.MethodPost, false, false)},
		{Name: "update_record", Description: "Update fields of a record.", write: true,
			InputSchema: obj([]string{"collection", "id", "data"}, map[string]any{"collection": str, "id": str, "data": map[string]any{"type": "object"}}), run: recordTool(http.MethodPatch, true, false)},
		{Name: "delete_record", Description: "Delete a record by id.", write: true,
			InputSchema: obj([]string{"collection", "id"}, map[string]any{"collection": str, "id": str}), run: recordTool(http.MethodDelete, true, false)},
		{Name: "count_records", Description: "Count records visible to the signed-in user by collection rule.",
			InputSchema: obj([]string{"collection"}, map[string]any{"collection": str, "filter": str}), run: recordTool(http.MethodGet, false, true)},
	}
}

func recordTool(method string, needsID, count bool) func(*core.RequestEvent, *apikeys.Key, map[string]any) (any, error) {
	return func(e *core.RequestEvent, key *apikeys.Key, a map[string]any) (any, error) {
		c, err := col(e.App, key, argStr(a, "collection"))
		if err != nil {
			return nil, err
		}
		id := ""
		if needsID {
			id = argStr(a, "id")
			if id == "" {
				return nil, errors.New("record id is required")
			}
		}
		query := url.Values{}
		if method == http.MethodGet && !needsID {
			if f := argStr(a, "filter"); f != "" {
				query.Set("filter", f)
			}
			if s := argStr(a, "sort"); s != "" && !count {
				query.Set("sort", s)
			}
			page := min(max(argInt(a, "page", 1), 1), 1000000)
			limit := min(max(argInt(a, "limit", 20), 1), 200)
			if count {
				page, limit = 1, 1
			}
			query.Set("page", strconv.Itoa(page))
			query.Set("perPage", strconv.Itoa(limit))
		}
		data, _ := a["data"].(map[string]any)
		raw, err := apis.DispatchScopedRecordAPI(e, method, c.Name, id, query, data)
		if err != nil {
			var apiErr *router.ApiError
			if errors.As(err, &apiErr) && apiErr.Status < 500 {
				return nil, errors.New(apiErr.Message)
			}
			return nil, errors.New("record operation failed")
		}
		if count {
			var out struct {
				Total int `json:"totalItems"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, errors.New("record count unavailable")
			}
			return map[string]any{"count": out.Total}, nil
		}
		return raw, nil
	}
}
