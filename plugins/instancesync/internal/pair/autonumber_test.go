package pair

import (
	"strings"
	"testing"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/cdc"
	"github.com/segz7448/novabase/tests"
)

// Server-local auto-numbers would collide between two writing instances.
func TestAutoNumberCollectionCannotEnroll(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	if err := cdc.Register(app, cdc.Config{Collections: "invoices"}); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	col := core.NewBaseCollection("invoices")
	col.Fields.Add(&core.TextField{Name: "title"}, &core.NumberField{Name: "number", OnlyInt: true, AutoNumber: true})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	schema, err := cdc.SchemaID(app, col)
	if err != nil {
		t.Fatal(err)
	}
	p := Pair{LocalID: "number-phone-0001", Epoch: "number-phone-0001-epoch", RemoteID: "number-server-0001", RemoteEpoch: "number-server-0001-epoch", Scope: map[string]Projection{col.Id: {Schema: schema, Fields: map[string]bool{"title": true}}}}
	if _, err := p.snapshotScope(app); err == nil || !strings.Contains(err.Error(), "auto-numbers") {
		t.Fatalf("auto-numbered collection was accepted: %v", err)
	}
}
