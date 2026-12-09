package agentpolicy

import "testing"

func TestEvaluate(t *testing.T) {
	p, err := Parse(`{"default":"deny","rules":[
	 {"tools":["delete_record"],"collections":["orders"],"effect":"approve"},
	 {"tools":["*_record"],"collections":["notes"],"effect":"allow"},
	 {"tools":["list_records","get_record"],"effect":"allow"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		tool, col, want string
		rule            int
	}{
		{"delete_record", "orders", "approve", 1},
		{"delete_record", "notes", "allow", 2},
		{"create_record", "notes", "allow", 2},
		{"create_record", "orders", "deny", 0},
		{"list_records", "orders", "allow", 3},
		{"call_function", "", "deny", 0},
	}
	for _, c := range cases {
		if got, rule := p.Evaluate(c.tool, c.col); got != c.want || rule != c.rule {
			t.Errorf("%s/%s: got %s rule %d, want %s rule %d", c.tool, c.col, got, rule, c.want, c.rule)
		}
	}
	for _, bad := range []string{`{"default":"x"}`, `{"rules":[{"tools":[],"effect":"allow"}]}`, `{"rules":[{"tools":["a"],"effect":"maybe"}]}`, `{"rules":[{"tools":["["],"effect":"allow"}]}`} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if p, err := Parse(""); p != nil || err != nil {
		t.Error("empty policy should be nil")
	}
	if !underCap("k", 2) || !underCap("k", 2) || underCap("k", 2) {
		t.Error("hourly cap")
	}
}
