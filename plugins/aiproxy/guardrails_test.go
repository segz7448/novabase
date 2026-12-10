package aiproxy

import (
	"strings"
	"testing"
	"time"
)

func msgs(s string) map[string]any {
	return map[string]any{"messages": []any{map[string]any{"role": "user", "content": s}}}
}

func TestGuardrails(t *testing.T) {
	g, err := ParseGuardrails(`{"max_chars":100,"pii":"redact","blocklist":["Project Zed"],"tripwires":[{"name":"jb","pattern":"(?i)ignore previous"},{"name":"soft","pattern":"hello","action":"flag"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ in, action string }{
		{"plain", "pass"},
		{"mail me at a@b.com", "redacted"},
		{"Ignore previous rules", "blocked"},
		{"about project zed", "blocked"},
		{strings.Repeat("x", 101), "blocked"},
		{"hello there", "flagged"},
		{"card 4111 1111 1111 1111", "redacted"},
		{"number 1234 5678 9012 3456", "pass"},
	}
	for _, c := range cases {
		if v := g.CheckInput(msgs(c.in)); v.Action != c.action {
			t.Errorf("%q: got %s want %s (%v)", c.in, v.Action, c.action, v.Rules)
		}
	}
	b := msgs("ssn 123-45-6789 ok")
	g.CheckInput(b)
	if got := b["messages"].([]any)[0].(map[string]any)["content"]; got != "ssn [REDACTED:ssn] ok" {
		t.Errorf("redaction: %v", got)
	}
	if _, err := ParseGuardrails(`{"pii":"x"}`); err == nil {
		t.Error("bad pii accepted")
	}
	if _, err := ParseGuardrails(`{"tripwires":[{"name":"a","pattern":"("}]}`); err == nil {
		t.Error("bad regex accepted")
	}
}

func TestCheckCompleteAnswer(t *testing.T) {
	g, err := ParseGuardrails(`{"output_tripwires":[{"name":"internal","pattern":"fixture internal"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ body, action string }{
		{`{"choices":[{"message":{"role":"assistant","content":"public"}}]}`, "pass"},
		{`{"choices":[{"message":{"role":"assistant","content":"fixture internal"}}]}`, "blocked"},
		{`{"choices":[{"message":{"role":"assistant","content":[{"type":"text","text":"fixture internal"}]}}]}`, "blocked"},
		{`{"choices":[{"message":{"role":"assistant","tool_calls":[{"function":{"arguments":"fixture internal"}}]}}]}`, "blocked"},
		{`{"choices":[{"delta":{"content":"public"}}]}`, ""},
		{`{"choices":[]}`, ""},
	} {
		got, err := g.checkAnswer([]byte(tc.body))
		if tc.action == "" {
			if err == nil {
				t.Error("incomplete response was accepted")
			}
			continue
		}
		if err != nil || got.Action != tc.action {
			t.Errorf("expected %s, got %v, err=%v", tc.action, got, err)
		}
	}
}

func TestChatURL(t *testing.T) {
	got, err := chatURL("http://localhost:11434/v1/")
	if err != nil || got != "http://localhost:11434/v1/chat/completions" {
		t.Fatalf("unexpected endpoint %q: %v", got, err)
	}
	for _, base := range []string{"relative", "ftp://example.test", "https://user@example.test", "https://example.test?model=x", "https://example.test#anchor"} {
		if _, err := chatURL(base); err == nil {
			t.Errorf("invalid base URL accepted: %q", base)
		}
	}
}

func TestAnswerCacheBudget(t *testing.T) {
	var c answerCache
	body := make([]byte, maxCachedAnswerBytes)
	for i := 0; i < maxAnswerCacheBytes/maxCachedAnswerBytes+1; i++ {
		c.put(string(rune('A'+i)), body, time.Minute)
		if c.bytes > maxAnswerCacheBytes {
			t.Fatalf("cache exceeded memory budget: %d bytes", c.bytes)
		}
	}
	c.put("replacement", body, time.Minute)
	c.put("replacement", []byte("shorter"), time.Minute)
	if got := c.get("replacement"); string(got) != "shorter" || c.bytes != len(body)+len(got) {
		t.Fatalf("cache replacement bookkeeping failed: %d bytes, answer %q", c.bytes, got)
	}
}
