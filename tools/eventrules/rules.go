// Package eventrules matches JSON events against JSON patterns.
//
// A pattern is a JSON object that mirrors the event. Every key must match
// (AND). A leaf is a list of alternatives (OR). Alternatives are plain values
// or one-key operator objects:
//
//	{"record":{"status":["paid","shipped"]}}                    status is paid or shipped
//	{"record":{"title":[{"prefix":"urgent"}]}}                  also "suffix", "contains", "wildcard" ("a*b"), "equals-ignore-case"
//	{"record":{"amount":[{"numeric":[">",100,"<=",500]}]}}      ops: = != < <= > >=
//	{"record":{"owner":[{"anything-but":["bot","system"]}]}}
//	{"record":{"note":[{"exists":false}]}}                      key missing or null
//	{"$or":[{"event":["create"]},{"record":{"vip":[true]}}]}    any of the sub-patterns
//
// If the event holds an array where the pattern has a leaf, the leaf matches
// when any element matches. A pattern key that the event lacks does not match,
// except with {"exists":false}. Patterns are checked with Validate before use.
package eventrules

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

// Validate parses and checks a pattern.
func Validate(pattern []byte) error {
	var p any
	if err := json.Unmarshal(pattern, &p); err != nil {
		return fmt.Errorf("pattern is not valid JSON: %w", err)
	}
	m, ok := p.(map[string]any)
	if !ok {
		return errors.New("pattern must be a JSON object")
	}
	return validateObj(m, "")
}

func validateObj(m map[string]any, path string) error {
	for k, v := range m {
		p := path + "/" + k
		if k == "$or" {
			arr, ok := v.([]any)
			if !ok || len(arr) == 0 {
				return fmt.Errorf("%s must be a non-empty array of patterns", p)
			}
			for i, s := range arr {
				sm, ok := s.(map[string]any)
				if !ok {
					return fmt.Errorf("%s/%d must be an object", p, i)
				}
				if err := validateObj(sm, p); err != nil {
					return err
				}
			}
			continue
		}
		switch t := v.(type) {
		case map[string]any:
			if err := validateObj(t, p); err != nil {
				return err
			}
		case []any:
			if len(t) == 0 {
				return fmt.Errorf("%s: empty list never matches", p)
			}
			for _, a := range t {
				if err := validateLeaf(a, p); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("%s: a leaf must be a list of values or operators", p)
		}
	}
	return nil
}

func validateLeaf(a any, p string) error {
	op, ok := a.(map[string]any)
	if !ok {
		return nil
	}
	if len(op) != 1 {
		return fmt.Errorf("%s: an operator object has exactly one key", p)
	}
	for k, v := range op {
		switch k {
		case "prefix", "suffix", "contains", "wildcard", "equals-ignore-case":
			if _, ok := v.(string); !ok {
				return fmt.Errorf("%s: %s needs a string", p, k)
			}
		case "exists":
			if _, ok := v.(bool); !ok {
				return fmt.Errorf("%s: exists needs true or false", p)
			}
		case "anything-but":
			if _, ok := v.([]any); !ok {
				return fmt.Errorf("%s: anything-but needs a list", p)
			}
		case "numeric":
			arr, ok := v.([]any)
			if !ok || len(arr) == 0 || len(arr)%2 != 0 || len(arr) > 4 {
				return fmt.Errorf("%s: numeric needs [op, number] or [op, number, op, number]", p)
			}
			for i := 0; i < len(arr); i += 2 {
				o, ok1 := arr[i].(string)
				_, ok2 := arr[i+1].(float64)
				if !ok1 || !ok2 || !strings.Contains(" = != < <= > >= ", " "+o+" ") {
					return fmt.Errorf("%s: bad numeric pair at %d", p, i)
				}
			}
		default:
			return fmt.Errorf("%s: unknown operator %q", p, k)
		}
	}
	return nil
}

// Match reports whether event (decoded JSON) matches pattern (decoded JSON object).
func Match(pattern, event map[string]any) bool {
	for k, pv := range pattern {
		if k == "$or" {
			any1 := false
			for _, s := range pv.([]any) {
				if Match(s.(map[string]any), event) {
					any1 = true
					break
				}
			}
			if !any1 {
				return false
			}
			continue
		}
		ev, present := event[k]
		switch t := pv.(type) {
		case map[string]any:
			if !present {
				if onlyNotExists(t) {
					continue
				}
				return false
			}
			if !matchNested(t, ev) {
				return false
			}
		case []any:
			if !matchLeaf(t, ev, present) {
				return false
			}
		}
	}
	return true
}

// onlyNotExists is true when a missing sub-object cannot violate the pattern
// because every leaf below accepts a missing key.
func onlyNotExists(m map[string]any) bool {
	for k, v := range m {
		if k == "$or" {
			return false
		}
		switch t := v.(type) {
		case map[string]any:
			if !onlyNotExists(t) {
				return false
			}
		case []any:
			if !matchLeaf(t, nil, false) {
				return false
			}
		}
	}
	return true
}

func matchNested(p map[string]any, ev any) bool {
	switch e := ev.(type) {
	case map[string]any:
		return Match(p, e)
	case []any:
		for _, el := range e {
			if m, ok := el.(map[string]any); ok && Match(p, m) {
				return true
			}
		}
	}
	return false
}

func matchLeaf(alts []any, ev any, present bool) bool {
	if arr, ok := ev.([]any); ok && present {
		for _, el := range arr {
			if matchLeaf(alts, el, true) {
				return true
			}
		}
		return false
	}
	for _, a := range alts {
		if matchAlt(a, ev, present) {
			return true
		}
	}
	return false
}

func matchAlt(a, ev any, present bool) bool {
	if op, ok := a.(map[string]any); ok {
		for k, v := range op {
			switch k {
			case "exists":
				has := present && ev != nil
				return has == v.(bool)
			case "anything-but":
				if !present || ev == nil {
					return false
				}
				for _, x := range v.([]any) {
					if equal(x, ev) {
						return false
					}
				}
				return true
			case "numeric":
				f, ok := ev.(float64)
				if !ok {
					return false
				}
				arr := v.([]any)
				for i := 0; i < len(arr); i += 2 {
					if !cmp(arr[i].(string), f, arr[i+1].(float64)) {
						return false
					}
				}
				return true
			}
			s, ok := ev.(string)
			if !ok {
				return false
			}
			pat := v.(string)
			switch k {
			case "prefix":
				return strings.HasPrefix(s, pat)
			case "suffix":
				return strings.HasSuffix(s, pat)
			case "contains":
				return strings.Contains(s, pat)
			case "equals-ignore-case":
				return strings.EqualFold(s, pat)
			case "wildcard":
				return wildcard(pat, s)
			}
		}
		return false
	}
	if !present {
		return false
	}
	return equal(a, ev)
}

func equal(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	switch x := a.(type) {
	case float64:
		y, ok := b.(float64)
		return ok && x == y
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	}
	return false
}

func cmp(op string, a, b float64) bool {
	switch op {
	case "=":
		return a == b
	case "!=":
		return a != b
	case "<":
		return a < b
	case "<=":
		return a <= b
	case ">":
		return a > b
	case ">=":
		return a >= b
	}
	return math.IsNaN(a)
}

// wildcard supports "*" only, matching any run of characters.
func wildcard(pat, s string) bool {
	parts := strings.Split(pat, "*")
	if len(parts) == 1 {
		return pat == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for i := 1; i < len(parts)-1; i++ {
		j := strings.Index(s, parts[i])
		if j < 0 {
			return false
		}
		s = s[j+len(parts[i]):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
}

// MatchJSON decodes both sides and matches. A pattern error returns false.
func MatchJSON(pattern, event []byte) bool {
	var p, e map[string]any
	if json.Unmarshal(pattern, &p) != nil || json.Unmarshal(event, &e) != nil {
		return false
	}
	return Match(p, e)
}
