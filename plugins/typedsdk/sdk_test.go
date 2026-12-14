package typedsdk

import (
	"bytes"
	"github.com/segz7448/novabase/core"
	"strings"
	"testing"
)

func TestDeterministicTypedSDK(t *testing.T) {
	c := core.NewBaseCollection("orders")
	c.Fields.Add(&core.NumberField{Name: "price", Required: true}, &core.SelectField{Name: "status", Values: []string{"z", "a"}, Required: true}, &core.TextField{Name: "hidden", Hidden: true})
	v := core.NewViewCollection("summary")
	a, err := Build([]*core.Collection{v, c})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Build([]*core.Collection{c, v})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("not deterministic")
	}
	src := string(a)
	for _, want := range []string{`"price": number;`, `"price"?: number;`, `"status": "" | "a" | "z";`, `"status": "a" | "z";`, `WritableName = "orders";`} {
		if !strings.Contains(src, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(src, `"hidden"`) {
		t.Fatal("hidden type leaked")
	}
}
