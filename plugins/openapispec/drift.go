package openapispec

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Compare detects potentially breaking removals and changes in the generated
// contract. Additions of paths and optional fields are compatible.
func Compare(before, after object) error {
	if before["openapi"] != "3.1.0" || after["openapi"] != "3.1.0" || asObj(before["paths"]) == nil || asObj(after["paths"]) == nil {
		return errors.New("expected two generated OpenAPI 3.1 documents")
	}
	var issues []string
	for path, value := range asObj(before["paths"]) {
		for method, edge := range asObj(value) {
			now := asObj(asObj(after["paths"])[path])[method]
			if now == nil || !equalJSON(now, edge) {
				issues = append(issues, method+" "+path+" was removed or changed")
			}
		}
	}
	oldSchemas := asObj(asObj(before["components"])["schemas"])
	newSchemas := asObj(asObj(after["components"])["schemas"])
	if oldSchemas == nil || newSchemas == nil {
		return errors.New("schema components are required")
	}
	for name, value := range oldSchemas {
		newer := asObj(newSchemas[name])
		if newer == nil {
			issues = append(issues, name+" schema removed")
			continue
		}
		old := asObj(value)
		for field, schema := range asObj(old["properties"]) {
			if !equalJSON(schema, asObj(newer["properties"])[field]) {
				issues = append(issues, name+"."+field+" removed or changed")
			}
		}
		prior := stringSet(old["required"])
		for field := range stringSet(newer["required"]) {
			if !prior[field] {
				issues = append(issues, name+"."+field+" became required")
			}
		}
	}
	if len(issues) == 0 {
		return nil
	}
	sort.Strings(issues)
	return fmt.Errorf("potential breaking OpenAPI drift:\n%s", strings.Join(issues, "\n"))
}
func asObj(v any) object {
	if x, ok := v.(object); ok {
		return x
	}
	return nil
}
func equalJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
func stringSet(v any) map[string]bool {
	m := map[string]bool{}
	switch values := v.(type) {
	case []string:
		for _, s := range values {
			m[s] = true
		}
	case []any:
		for _, x := range values {
			if s, ok := x.(string); ok {
				m[s] = true
			}
		}
	}
	return m
}
