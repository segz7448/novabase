package apis

import "testing"

func TestAggregateConfiguration(t *testing.T) {
	for _, bad := range []string{"foo", "foo.*.bar", "_system.number", "foo.0", "foo.amount,", "foo.a);"} {
		if _, err := parseAggregateSelection(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	cfg, err := parseAggregateSelection("shop.amount, other.*,shop.quantity")
	if err != nil || !cfg["shop"]["amount"] || !cfg["shop"]["quantity"] || !cfg["other"]["*"] || len(cfg) != 2 {
		t.Fatalf("unexpected selection %#v: %v", cfg, err)
	}
	cfg, err = parseAggregateSelection("")
	if err != nil || len(cfg) != 0 {
		t.Fatalf("empty config initializes collections: %#v: %v", cfg, err)
	}
}
