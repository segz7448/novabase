// Package contractguard validates the JSON request-body subset of OpenAPI 3.0/3.1.
package contractguard

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const maxBody = 1 << 20
const maxSpec = 1 << 20

var segment = regexp.MustCompile(`^[a-zA-Z0-9_.~-]+$`)
var parameter = regexp.MustCompile(`^\{[a-zA-Z_][a-zA-Z0-9_]*\}$`)

type schema struct {
	Type          string             `json:"type"`
	Properties    map[string]*schema `json:"properties"`
	Required      []string           `json:"required"`
	Items         *schema            `json:"items"`
	Enum          []any              `json:"enum"`
	Min, Max      *big.Rat
	MinLength     *int `json:"minLength"`
	MaxLength     *int `json:"maxLength"`
	MinItems      *int `json:"minItems"`
	MaxItems      *int `json:"maxItems"`
	MinProperties *int `json:"minProperties"`
	MaxProperties *int `json:"maxProperties"`
	Additional    bool
	Pattern       *regexp.Regexp
}

type rule struct {
	Method, Path string
	Parts        []string
	Shape        *schema
	Required     bool
}

type compiled struct {
	Mode     string          `json:"mode"`
	Document json.RawMessage `json:"document,omitempty"`
	byMethod map[string][]rule
	Count    int `json:"guardedOperations"`
}

func exactDecode(raw []byte, into any) error {
	if !jsontext.Value(raw).IsValid() {
		return errors.New("Expected one JSON value with unique keys.")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(into)
}

func compile(mode string, doc json.RawMessage) (*compiled, error) {
	c := &compiled{Mode: mode, Document: doc, byMethod: map[string][]rule{}}
	if mode != "off" && mode != "report" && mode != "enforce" {
		return nil, errors.New("Choose off, report or enforce.")
	}
	if len(doc) == 0 || bytes.Equal(doc, []byte("null")) {
		if mode == "off" {
			c.Document = nil
			return c, nil
		}
		return nil, errors.New("Upload an OpenAPI document before enabling the guard.")
	}
	if len(doc) > maxSpec {
		return nil, errors.New("The OpenAPI document exceeds 1 MiB.")
	}
	var source struct {
		Version    string                                `json:"openapi"`
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := exactDecode(doc, &source); err != nil {
		return nil, errors.New("Invalid OpenAPI JSON.")
	}
	if !(strings.HasPrefix(source.Version, "3.0.") || strings.HasPrefix(source.Version, "3.1.")) {
		return nil, errors.New("Use OpenAPI 3.0 or 3.1.")
	}
	budget := 10000
	for path, operations := range source.Paths {
		if !strings.HasPrefix(path, "/api/") || path == "/api/batch" || (path == "/api/novabase/api-contract" || strings.HasPrefix(path, "/api/novabase/api-contract/")) {
			return nil, fmt.Errorf("Cannot guard path %q. Use application /api/ routes, excluding the batch and guard settings routes.", path)
		}
		parts := strings.Split(path[1:], "/")
		if len(path) > 300 || len(parts) > 20 {
			return nil, errors.New("Contract path is too long.")
		}
		seenParams := map[string]bool{}
		for _, s := range parts {
			if parameter.MatchString(s) && !seenParams[s] {
				seenParams[s] = true
				continue
			}
			if !segment.MatchString(s) || s == "." || s == ".." {
				return nil, fmt.Errorf("Invalid path %q.", path)
			}
		}
		for method, raw := range operations {
			if method == "$ref" {
				return nil, fmt.Errorf("Path references are not supported at %s.", path)
			}
			switch method {
			case "get", "head", "post", "put", "patch", "delete", "options", "trace":
			default:
				continue
			}
			var op struct {
				Body json.RawMessage `json:"requestBody"`
			}
			if err := exactDecode(raw, &op); err != nil {
				return nil, fmt.Errorf("Invalid operation at %s %s.", method, path)
			}
			if len(op.Body) == 0 {
				continue
			} // read operations in the exported contract have no request body
			var body struct {
				Ref      string `json:"$ref"`
				Required bool   `json:"required"`
				Content  map[string]struct {
					Schema json.RawMessage `json:"schema"`
				} `json:"content"`
			}
			if err := exactDecode(op.Body, &body); err != nil || body.Ref != "" || len(body.Content) != 1 || len(body.Content["application/json"].Schema) == 0 {
				return nil, fmt.Errorf("%s %s must define an inline application/json requestBody schema only.", strings.ToUpper(method), path)
			}
			shape, err := parseSchema(body.Content["application/json"].Schema, source.Components.Schemas, map[string]bool{}, 0, &budget)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", strings.ToUpper(method), path, err)
			}
			key := strings.ToUpper(method)
			for _, old := range c.byMethod[key] {
				if overlaps(old.Parts, parts) {
					return nil, fmt.Errorf("Ambiguous routes for %s: %s and %s.", key, old.Path, path)
				}
			}
			c.byMethod[key] = append(c.byMethod[key], rule{Method: key, Path: path, Parts: parts, Shape: shape, Required: body.Required})
			c.Count++
			if c.Count > 250 {
				return nil, errors.New("A contract can guard up to 250 operations.")
			}
		}
	}
	if c.Count == 0 {
		return nil, errors.New("No application/json request bodies are defined.")
	}
	return c, nil
}

func overlaps(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] && !parameter.MatchString(a[i]) && !parameter.MatchString(b[i]) {
			if i != 2 || a[0] != "api" || a[1] != "collections" || b[0] != "api" || b[1] != "collections" || !strings.EqualFold(a[i], b[i]) {
				return false
			}
		}
	}
	return true
}

func parseSchema(raw json.RawMessage, refs map[string]json.RawMessage, seen map[string]bool, depth int, budget *int) (*schema, error) {
	*budget--
	if depth > 24 || *budget < 0 {
		return nil, errors.New("Schema is too complex or deeply nested.")
	}
	var m map[string]json.RawMessage
	if err := exactDecode(raw, &m); err != nil || m == nil {
		return nil, errors.New("Expected an object schema definition.")
	}
	s := &schema{Additional: true}
	if v, ok := m["$ref"]; ok {
		var ref string
		if len(m) != 1 || json.Unmarshal(v, &ref) != nil || !strings.HasPrefix(ref, "#/components/schemas/") {
			return nil, errors.New("Use local component references without sibling constraints.")
		}
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		if len(refs[name]) == 0 || seen[name] {
			return nil, errors.New("A local reference is missing or recursive.")
		}
		seen[name] = true
		defer delete(seen, name)
		return parseSchema(refs[name], refs, seen, depth+1, budget)
	}
	for k, v := range m {
		var err error
		switch k {
		case "description", "title", "example", "examples", "default", "deprecated", "$comment":
			continue
		case "type":
			err = json.Unmarshal(v, &s.Type)
		case "properties":
			var props map[string]json.RawMessage
			if err = json.Unmarshal(v, &props); err == nil && props != nil {
				s.Properties = make(map[string]*schema, len(props))
				for key, prop := range props {
					s.Properties[key], err = parseSchema(prop, refs, seen, depth+1, budget)
					if err != nil {
						break
					}
				}
			} else if err == nil {
				err = errors.New("expected object")
			}
		case "items":
			s.Items, err = parseSchema(v, refs, seen, depth+1, budget)
		case "required":
			err = json.Unmarshal(v, &s.Required)
			if s.Required == nil {
				err = errors.New("expected array")
			}
		case "enum":
			err = exactDecode(v, &s.Enum)
			if err == nil && (len(s.Enum) == 0 || len(s.Enum) > 256) {
				err = errors.New("expected 1 to 256 values")
			}
			for _, value := range s.Enum {
				switch value.(type) {
				case nil, bool, string, json.Number:
				default:
					err = errors.New("enum supports scalar values only")
				}
			}
		case "additionalProperties":
			if !bytes.Equal(v, []byte("true")) && !bytes.Equal(v, []byte("false")) {
				err = errors.New("expected boolean")
			} else {
				err = json.Unmarshal(v, &s.Additional)
			}
		case "minimum", "maximum":
			var val any
			err = exactDecode(v, &val)
			n, ok := val.(json.Number)
			bound := rat(n)
			if !ok || bound == nil {
				err = errors.New("expected bounded number")
			} else if k == "minimum" {
				s.Min = bound
			} else {
				s.Max = bound
			}
		case "minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties":
			dst := map[string]**int{"minLength": &s.MinLength, "maxLength": &s.MaxLength, "minItems": &s.MinItems, "maxItems": &s.MaxItems, "minProperties": &s.MinProperties, "maxProperties": &s.MaxProperties}[k]
			err = json.Unmarshal(v, dst)
			if err == nil && (*dst == nil || **dst < 0 || **dst > maxBody) {
				err = errors.New("expected a nonnegative integer")
			}
		case "pattern":
			var p string
			if err = json.Unmarshal(v, &p); err == nil && len(p) <= 256 && !bytes.Equal(v, []byte("null")) {
				s.Pattern, err = regexp.Compile(p)
			} else if err == nil {
				err = errors.New("expected an RE2 string of up to 256 bytes")
			}
		default:
			return nil, fmt.Errorf("Unsupported request schema keyword %q.", k)
		}
		if err != nil {
			return nil, fmt.Errorf("Invalid request schema keyword %q: %w", k, err)
		}
	}
	if _, present := m["type"]; present && s.Type == "" {
		return nil, errors.New("type must be a supported nonempty string.")
	}
	switch s.Type {
	case "", "object", "array", "string", "integer", "number", "boolean", "null":
	default:
		return nil, errors.New("Unsupported request schema type.")
	}
	if s.Min != nil && s.Max != nil && s.Min.Cmp(s.Max) > 0 {
		return nil, errors.New("minimum exceeds maximum.")
	}
	for _, pair := range [][2]*int{{s.MinItems, s.MaxItems}, {s.MinLength, s.MaxLength}, {s.MinProperties, s.MaxProperties}} {
		if pair[0] != nil && pair[1] != nil && *pair[0] > *pair[1] {
			return nil, errors.New("A minimum exceeds its maximum.")
		}
	}
	return s, nil
}

func rat(n json.Number) *big.Rat {
	text := string(n)
	if len(text) == 0 || len(text) > 128 {
		return nil
	}
	if i := strings.IndexAny(text, "eE"); i >= 0 && len(strings.TrimLeft(text[i+1:], "+-0")) > 3 {
		return nil
	}
	r, ok := new(big.Rat).SetString(text)
	if !ok {
		return nil
	}
	return r
}

func (s *schema) check(v any, depth int) string {
	if depth > 32 {
		return "json_depth"
	}
	if s.Type != "" {
		switch v.(type) {
		case map[string]any:
			if s.Type != "object" {
				return "type"
			}
		case []any:
			if s.Type != "array" {
				return "type"
			}
		case string:
			if s.Type != "string" {
				return "type"
			}
		case json.Number:
			if s.Type != "number" && s.Type != "integer" {
				return "type"
			}
		case bool:
			if s.Type != "boolean" {
				return "type"
			}
		case nil:
			if s.Type != "null" {
				return "type"
			}
		default:
			return "type"
		}
	}
	if len(s.Enum) > 0 && !slices.ContainsFunc(s.Enum, func(allowed any) bool { return scalarEqual(v, allowed) }) {
		return "enum"
	}
	switch value := v.(type) {
	case map[string]any:
		if outOfBounds(len(value), s.MinProperties, s.MaxProperties) {
			return "property_count"
		}
		for _, key := range s.Required {
			if _, ok := value[key]; !ok {
				return "required_property"
			}
		}
		for key, raw := range value {
			if child := s.Properties[key]; child != nil {
				if result := child.check(raw, depth+1); result != "" {
					return result
				}
			} else if !s.Additional {
				return "unknown_property"
			}
		}
	case []any:
		if outOfBounds(len(value), s.MinItems, s.MaxItems) {
			return "item_count"
		}
		if s.Items != nil {
			for _, item := range value {
				if result := s.Items.check(item, depth+1); result != "" {
					return result
				}
			}
		}
	case string:
		if outOfBounds(utf8.RuneCountInString(value), s.MinLength, s.MaxLength) {
			return "string_length"
		}
		if s.Pattern != nil && !s.Pattern.MatchString(value) {
			return "pattern"
		}
	case json.Number:
		n := rat(value)
		if n == nil || (s.Type == "integer" && !n.IsInt()) {
			return "number"
		}
		if (s.Min != nil && n.Cmp(s.Min) < 0) || (s.Max != nil && n.Cmp(s.Max) > 0) {
			return "number_range"
		}
	}
	return ""
}

func outOfBounds(n int, min, max *int) bool {
	return (min != nil && n < *min) || (max != nil && n > *max)
}
func scalarEqual(a, b any) bool {
	if n, ok := a.(json.Number); ok {
		if m, ok := b.(json.Number); ok {
			x, y := rat(n), rat(m)
			return x != nil && y != nil && x.Cmp(y) == 0
		}
		return false
	}
	switch a.(type) {
	case bool, string, nil:
		return a == b
	}
	return false
}
