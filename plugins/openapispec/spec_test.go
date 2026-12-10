package openapispec

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/segz7448/novabase/core"
)

func TestSchemaExportAndDrift(t *testing.T) {
	var cols []*core.Collection
	fixture := `[{"name":"orders","type":"base","listRule":"","viewRule":"@request.auth.id != ''","createRule":"","updateRule":"","fields":[{"type":"text","name":"label","required":true},{"type":"text","name":"secret","hidden":true}]},{"name":"_superusers","type":"auth","system":true,"fields":[]}]`
	if err := json.Unmarshal([]byte(fixture), &cols); err != nil {
		t.Fatal(err)
	}
	baseline, err := Build(cols, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(baseline)
	if err != nil {
		t.Fatal(err)
	}
	str := string(raw)
	for _, want := range []string{"/api/collections/orders/records", "x-novabase-policy-filtered", "required", "1.0.0"} {
		if !strings.Contains(str, want) {
			t.Fatalf("missing %q", want)
		}
	}
	for _, excluded := range []string{"secret", "_superusers", "@request"} {
		if strings.Contains(str, excluded) {
			t.Fatalf("internal field or rule leaked: %s", excluded)
		}
	}
	cols[0].Fields.Add(&core.BoolField{Name: "newOptional"})
	current, err := Build(cols, "1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if err := Compare(baseline, current); err != nil {
		t.Fatal(err)
	}
	cols[0].Fields.Add(&core.TextField{Name: "newRequired", Required: true})
	cols[0].ListRule = nil
	current, err = Build(cols, "2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if err := Compare(baseline, current); err == nil || !strings.Contains(err.Error(), "newRequired became required") || !strings.Contains(err.Error(), "get /api/collections/orders/records") {
		t.Fatalf("unexpected drift: %v", err)
	}
}
