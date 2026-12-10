package aiproxy

import (
	"encoding/json"
	jsonStrict "encoding/json/v2"
	"fmt"
	"regexp"
	"strings"
)

// Guardrails is the optional "guardrails" JSON field of a provider record:
//
//	{
//	  "max_chars": 8000,                  // reject prompts longer than this (all message text)
//	  "pii": "block" | "redact",          // detect emails, phone numbers, SSNs, card numbers, API keys
//	  "blocklist": ["internal-codename"], // case-insensitive substrings that block the call
//	  "tripwires": [{"name":"jailbreak","pattern":"(?i)ignore (all )?previous","action":"block"|"flag"}],
//	  "output_tripwires": [{"name":"leak","pattern":"BEGIN PRIVATE KEY","action":"block"}]
//	}
//
// Prompt text is never stored. Traces keep only rule names and counts.
type Guardrails struct {
	MaxChars        int        `json:"max_chars"`
	PII             string     `json:"pii"`
	Blocklist       []string   `json:"blocklist"`
	Tripwires       []Tripwire `json:"tripwires"`
	OutputTripwires []Tripwire `json:"output_tripwires"`
}

type Tripwire struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
	Action  string `json:"action"`
	re      *regexp.Regexp
}

var piiRules = []struct {
	name string
	re   *regexp.Regexp
}{
	{"email", regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)},
	{"ssn", regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)},
	{"api_key", regexp.MustCompile(`\b(?:sk|pk|rk)-[A-Za-z0-9_\-]{16,}\b|\bAKIA[0-9A-Z]{16}\b|\bghp_[A-Za-z0-9]{30,}\b`)},
	{"card", regexp.MustCompile(`\b(?:\d[ \-]?){13,19}\b`)},
	{"phone", regexp.MustCompile(`(?:\+\d{1,3}[ \-.]?)?\(?\b\d{3}\)?[ \-.]\d{3}[ \-.]\d{4}\b`)},
}

func luhn(s string) bool {
	sum, alt, n := 0, false, 0
	for i := len(s) - 1; i >= 0; i-- {
		c := s[i]
		if c < '0' || c > '9' {
			continue
		}
		d := int(c - '0')
		if alt {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
		alt = !alt
		n++
	}
	return n >= 13 && sum%10 == 0
}

// ParseGuardrails parses and validates a guardrails config. Empty means none.
func ParseGuardrails(raw string) (*Guardrails, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || raw == "{}" {
		return nil, nil
	}
	g := &Guardrails{}
	if err := json.Unmarshal([]byte(raw), g); err != nil {
		return nil, err
	}
	switch g.PII {
	case "", "block", "redact":
	default:
		return nil, fmt.Errorf("pii must be block or redact")
	}
	for _, list := range []*[]Tripwire{&g.Tripwires, &g.OutputTripwires} {
		for i := range *list {
			t := &(*list)[i]
			if t.Name == "" {
				return nil, fmt.Errorf("every tripwire needs a name")
			}
			if t.Action == "" {
				t.Action = "block"
			}
			if t.Action != "block" && t.Action != "flag" {
				return nil, fmt.Errorf("tripwire %q: action must be block or flag", t.Name)
			}
			re, err := regexp.Compile(t.Pattern)
			if err != nil {
				return nil, fmt.Errorf("tripwire %q: %w", t.Name, err)
			}
			t.re = re
		}
	}
	return g, nil
}

// Verdict is what the guardrails decided about one request.
type Verdict struct {
	Action  string         `json:"action"` // pass, redacted, flagged, blocked
	Rules   []string       `json:"rules"`
	Counts  map[string]int `json:"counts,omitempty"`
	Chars   int            `json:"chars"`
	Message string         `json:"-"`
}

func (v *Verdict) hit(rule string) {
	for _, r := range v.Rules {
		if r == rule {
			return
		}
	}
	v.Rules = append(v.Rules, rule)
}

func (v *Verdict) escalate(a string) {
	rank := map[string]int{"pass": 0, "flagged": 1, "redacted": 2, "blocked": 3}
	if rank[a] > rank[v.Action] {
		v.Action = a
	}
}

func redactPII(s string, v *Verdict) string {
	for _, r := range piiRules {
		s = r.re.ReplaceAllStringFunc(s, func(m string) string {
			if r.name == "card" && !luhn(m) {
				return m
			}
			v.Counts[r.name]++
			v.hit("pii:" + r.name)
			return "[REDACTED:" + r.name + "]"
		})
	}
	return s
}

// CheckInput applies the guardrails to body["messages"], rewriting text in place
// when pii is "redact".
func (g *Guardrails) CheckInput(body map[string]any) *Verdict {
	v := &Verdict{Action: "pass", Counts: map[string]int{}}
	if g == nil {
		return v
	}
	msgs, _ := body["messages"].([]any)
	var all strings.Builder
	mutate := func(fn func(string) string) {
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			switch c := mm["content"].(type) {
			case string:
				mm["content"] = fn(c)
			case []any:
				for _, part := range c {
					if pm, ok := part.(map[string]any); ok {
						if t, ok := pm["text"].(string); ok {
							pm["text"] = fn(t)
						}
					}
				}
			}
		}
	}
	mutate(func(s string) string { all.WriteString(s); all.WriteString("\n"); return s })
	text := all.String()
	v.Chars = len([]rune(text))
	if g.MaxChars > 0 && v.Chars > g.MaxChars {
		v.hit("max_chars")
		v.escalate("blocked")
		v.Message = fmt.Sprintf("Prompt is %d characters, the limit is %d.", v.Chars, g.MaxChars)
		return v
	}
	low := strings.ToLower(text)
	for _, b := range g.Blocklist {
		if b = strings.ToLower(strings.TrimSpace(b)); b != "" && strings.Contains(low, b) {
			v.hit("blocklist")
			v.escalate("blocked")
			v.Message = "Prompt contains a blocked term."
		}
	}
	for _, t := range g.Tripwires {
		if t.re.MatchString(text) {
			v.hit("tripwire:" + t.Name)
			if t.Action == "block" {
				v.escalate("blocked")
				v.Message = "Prompt tripped the " + t.Name + " tripwire."
			} else {
				v.escalate("flagged")
			}
		}
	}
	if v.Action == "blocked" {
		return v
	}
	if g.PII != "" {
		var probe Verdict
		probe.Counts = map[string]int{}
		for _, r := range piiRules {
			for _, m := range r.re.FindAllString(text, -1) {
				if r.name == "card" && !luhn(m) {
					continue
				}
				probe.hit("pii:" + r.name)
				probe.Counts[r.name]++
			}
		}
		if len(probe.Rules) > 0 {
			if g.PII == "block" {
				for _, r := range probe.Rules {
					v.hit(r)
				}
				v.Counts = probe.Counts
				v.escalate("blocked")
				v.Message = "Prompt contains personal data (" + strings.Join(probe.Rules, ", ") + ")."
			} else {
				mutate(func(s string) string { return redactPII(s, v) })
				v.escalate("redacted")
			}
		}
	}
	return v
}

// CheckOutput runs output tripwires over a complete (non streamed) answer.
func (g *Guardrails) CheckOutput(text string, v *Verdict) {
	if g == nil {
		return
	}
	for _, t := range g.OutputTripwires {
		if t.re.MatchString(text) {
			v.hit("output:" + t.Name)
			if t.Action == "block" {
				v.escalate("blocked")
				v.Message = "The answer tripped the " + t.Name + " output tripwire."
			} else {
				v.escalate("flagged")
			}
		}
	}
}

func (g *Guardrails) hasOutputTripwires() bool {
	return g != nil && len(g.OutputTripwires) > 0
}

// checkAnswer fails closed if the provider doesn't return complete chat choices.
// Inspect assistant message strings (including structured content and tool arguments),
// not transport metadata such as request IDs or usage stats.
func (g *Guardrails) checkAnswer(body []byte) (*Verdict, error) {
	if !g.hasOutputTripwires() {
		return nil, nil
	}
	var answer struct {
		Choices []struct {
			Message map[string]any `json:"message"`
		} `json:"choices"`
	}
	if err := jsonStrict.Unmarshal(body, &answer); err != nil || len(answer.Choices) == 0 {
		return nil, fmt.Errorf("expected complete chat completion choices")
	}
	v := &Verdict{Action: "pass", Counts: map[string]int{}}
	var inspect func(any)
	inspect = func(value any) {
		switch x := value.(type) {
		case string:
			g.CheckOutput(x, v)
		case []any:
			for _, child := range x {
				inspect(child)
			}
		case map[string]any:
			for _, child := range x {
				inspect(child)
			}
		}
	}
	for _, choice := range answer.Choices {
		if len(choice.Message) == 0 {
			return nil, fmt.Errorf("expected a complete chat completion message")
		}
		for field, value := range choice.Message {
			if field != "role" {
				inspect(value)
			}
		}
	}
	return v, nil
}
