// Package openapispec exports deterministic OpenAPI for the collection CRUD API.
package openapispec

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/segz7448/novabase/core"
	"github.com/spf13/cobra"
)

type object = map[string]any

const maxDocument = 16 << 20

var collectionName = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)

func Register(root *cobra.Command) {
	var source, version, baseline string
	group := &cobra.Command{Use: "openapi", Short: "Export or check schema-derived OpenAPI for collection records"}
	export := &cobra.Command{Use: "export", Args: cobra.NoArgs, SilenceUsage: true, Annotations: map[string]string{core.SkipBootstrapAnnotation: "true"}, RunE: func(cmd *cobra.Command, _ []string) error {
		var cols []*core.Collection
		if err := readJSON(source, &cols); err != nil {
			return err
		}
		spec, err := Build(cols, version)
		if err != nil {
			return err
		}
		return writeJSON(cmd.OutOrStdout(), spec)
	}}
	check := &cobra.Command{Use: "check CURRENT", Args: cobra.ExactArgs(1), SilenceUsage: true, Annotations: map[string]string{core.SkipBootstrapAnnotation: "true"}, RunE: func(cmd *cobra.Command, args []string) error {
		var before, after object
		if err := readJSON(baseline, &before); err != nil {
			return err
		}
		if err := readJSON(args[0], &after); err != nil {
			return err
		}
		if err := Compare(before, after); err != nil {
			return err
		}
		_, err := fmt.Fprintln(cmd.OutOrStdout(), "OpenAPI compatibility check passed.")
		return err
	}}
	export.Flags().StringVar(&source, "collections", "", "Path to the JSON array from the Studio collection export")
	export.Flags().StringVar(&version, "version-label", "", "Contract version for OpenAPI info.version")
	check.Flags().StringVar(&baseline, "baseline", "", "Versioned baseline OpenAPI JSON")
	group.AddCommand(export, check)
	root.AddCommand(group)
}

func readJSON(path string, dst any) error {
	if path == "" {
		return errors.New("a JSON input path is required")
	}
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxDocument+1))
	if err != nil {
		return err
	}
	if len(raw) > maxDocument {
		return errors.New("JSON input exceeded 16 MiB")
	}
	return json.Unmarshal(raw, dst)
}
func writeJSON(w io.Writer, value any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

func Build(cols []*core.Collection, version string) (object, error) {
	if strings.TrimSpace(version) == "" || len(version) > 64 {
		return nil, errors.New("a contract version of 1 to 64 characters is required")
	}
	outPaths, schemas := object{}, object{}
	used := map[string]bool{}
	for _, c := range cols {
		if c == nil {
			return nil, errors.New("null collection in source")
		}
		if c.System || strings.HasPrefix(c.Name, "_") {
			continue
		}
		if !collectionName.MatchString(c.Name) || used[strings.ToLower(c.Name)] {
			return nil, errors.New("invalid or duplicate collection name")
		}
		used[strings.ToLower(c.Name)] = true
		response, creates, updates := object{}, object{}, object{}
		var required []string
		for _, field := range c.Fields {
			if field == nil {
				return nil, errors.New("null field in collection source")
			}
			name := field.GetName()
			if field.GetHidden() || field.Type() == "password" {
				continue
			}
			response[name] = fieldSchema(field)
			if field.GetSystem() || field.Type() == "autodate" || field.Type() == "file" {
				continue
			}
			creates[name] = fieldSchema(field)
			updates[name] = fieldSchema(field)
			if isRequired(field) {
				required = append(required, name)
			}
		}
		if _, ok := response["id"]; !ok {
			response["id"] = object{"type": "string"}
		}
		sort.Strings(required)
		schemas[c.Name] = object{"type": "object", "properties": response}
		create := object{"type": "object", "properties": creates}
		if len(required) > 0 {
			create["required"] = required
		}
		schemas[c.Name+".Create"] = create
		schemas[c.Name+".Update"] = object{"type": "object", "properties": updates}
		base := "/api/collections/" + c.Name + "/records"
		collection, item := object{}, object{}
		ref := reference(c.Name)
		start := func(op object, rule *string) object {
			if rule != nil && strings.TrimSpace(*rule) != "" {
				op["x-novabase-policy-filtered"] = true
			}
			return op
		}
		if c.ListRule != nil {
			collection["get"] = start(operation(c.Name+"_list", 200, object{"type": "object", "properties": object{"page": object{"type": "integer"}, "perPage": object{"type": "integer"}, "totalPages": object{"type": "integer"}, "totalItems": object{"type": "integer"}, "items": object{"type": "array", "items": ref}}}, nil), c.ListRule)
		}
		if c.ViewRule != nil {
			item["get"] = start(operation(c.Name+"_view", 200, ref, nil), c.ViewRule)
		}
		if !c.IsView() {
			if c.CreateRule != nil {
				collection["post"] = start(operation(c.Name+"_create", 200, ref, reference(c.Name+".Create")), c.CreateRule)
			}
			if c.UpdateRule != nil {
				item["patch"] = start(operation(c.Name+"_update", 200, ref, reference(c.Name+".Update")), c.UpdateRule)
			}
			if c.DeleteRule != nil {
				item["delete"] = start(operation(c.Name+"_delete", 204, nil, nil), c.DeleteRule)
			}
		}
		if len(collection) > 0 {
			outPaths[base] = collection
		}
		if len(item) > 0 {
			item["parameters"] = []object{{"name": "id", "in": "path", "required": true, "schema": object{"type": "string"}}}
			outPaths[base+"/{id}"] = item
		}
	}
	return object{"openapi": "3.1.0", "info": object{"title": "NOVABASE collection records", "version": version}, "paths": outPaths, "components": object{"schemas": schemas}}, nil
}

func reference(name string) object { return object{"$ref": "#/components/schemas/" + name} }
func operation(id string, status int, response, request object) object {
	success := object{"description": "Success"}
	if response != nil {
		success["content"] = object{"application/json": object{"schema": response}}
	}
	op := object{"operationId": id, "responses": object{fmt.Sprint(status): success, "default": object{"description": "Request failed or record not accessible"}}}
	if request != nil {
		op["requestBody"] = object{"required": true, "content": object{"application/json": object{"schema": request}}}
	}
	return op
}

func isRequired(f core.Field) bool {
	raw, err := json.Marshal(f)
	if err != nil {
		return false
	}
	var in struct {
		Required bool `json:"required"`
	}
	_ = json.Unmarshal(raw, &in)
	return in.Required
}

func fieldSchema(f core.Field) object {
	switch v := f.(type) {
	case *core.BoolField:
		return object{"type": "boolean"}
	case *core.NumberField:
		out := object{"type": "number"}
		if v.OnlyInt {
			out["type"] = "integer"
		}
		if v.Min != nil {
			out["minimum"] = *v.Min
		}
		if v.Max != nil {
			out["maximum"] = *v.Max
		}
		return out
	case *core.TextField:
		out := object{"type": "string"}
		if v.Min > 0 {
			out["minLength"] = v.Min
		}
		if v.Max > 0 {
			out["maxLength"] = v.Max
		}
		if v.Pattern != "" {
			out["pattern"] = v.Pattern
		}
		return out
	case *core.SelectField:
		vals := append([]string(nil), v.Values...)
		sort.Strings(vals)
		if !v.IsMultiple() {
			vals = append([]string{""}, vals...)
		}
		schema := object{"type": "string", "enum": vals}
		if v.IsMultiple() {
			return object{"type": "array", "maxItems": v.MaxSelect, "items": schema}
		}
		return schema
	case *core.RelationField:
		if v.IsMultiple() {
			return object{"type": "array", "maxItems": v.MaxSelect, "items": object{"type": "string"}}
		}
	case *core.FileField:
		if v.IsMultiple() {
			return object{"type": "array", "maxItems": v.MaxSelect, "items": object{"type": "string"}}
		}
	case *core.GeoPointField:
		return object{"type": "object", "properties": object{"lat": object{"type": "number"}, "lon": object{"type": "number"}}}
	case *core.JSONField:
		return object{}
	}
	return object{"type": "string"}
}
