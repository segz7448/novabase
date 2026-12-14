package prompts

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReplaySchemaSubset(t *testing.T) {
	var s schema
	if err := readStrict([]byte(`{"type":"object","required":["values"],"properties":{"values":{"type":"array","items":{"type":"integer"}}},"additionalProperties":false}`), &s); err != nil || !validateSchema(&s, 0) {
		t.Fatalf("schema: %v", err)
	}
	for _, tc := range []struct {
		raw  string
		pass bool
	}{
		{`{"values":[1,1.0,1e3,9223372036854775808]}`, true}, {`{"values":[1.1]}`, false}, {`{"values":[1e20000000]}`, false}, {`{"values":[],"extra":true}`, false}, {`{}`, false},
	} {
		var value any
		if err := readStrict([]byte(tc.raw), &value); err != nil {
			t.Fatal(err)
		}
		if got := matchesSchema(&s, value); got != tc.pass {
			t.Errorf("%s: got %t", tc.raw, got)
		}
	}
	if readStrict([]byte(`{"type":"string","$ref":"https://do-not-fetch.test"}`), &s) == nil {
		t.Fatal("accepted a reference")
	}
}
func TestBoundedFixtureRendering(t *testing.T) {
	out, err := boundedRender("Hi {{who}} {{n}}", map[string]any{"who": "world"}, map[string]any{"n": json.Number("12")})
	if err != nil || out != "Hi world 12" {
		t.Fatalf("got %q: %v", out, err)
	}
	if _, err := boundedRender(strings.Repeat("{{import}}", 1000), nil, map[string]any{"import": strings.Repeat("x", 1000)}); err == nil {
		t.Fatal("render budget not enforced")
	}
	if _, err := boundedRender("Hi {{missing}}", nil, nil); err == nil {
		t.Fatal("accepted missing input")
	}
}
