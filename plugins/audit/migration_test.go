package audit

import (
	"strings"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/types"
)

func TestLegacyPayloadsSealedWithoutChangingChain(t *testing.T) {
	t.Setenv("NB_CRYPT_KEY", "")
	t.Setenv("NB_SECRETS_KEY", "")
	t.Setenv("NB_AUDIT_KEY", "synthetic-existing-hmac-fixture")
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	// Reproduce only the data format of a legitimate historical audit event,
	// before registering the revised audit plugin and its storage protections.
	p := &plugin{app: app}
	if err := p.ensureCollection(); err != nil {
		t.Fatal(err)
	}
	col, err := app.FindCollectionByNameOrId(CollectionName)
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(col)
	r.Set("event", "create")
	r.Set("collection", "notes")
	r.Set("diff", types.JSONRaw(`{"note":"synthetic historical value"}`))
	if err := saveChained(app, r); err != nil {
		t.Fatal(err)
	}
	n, head, problem, err := Verify(app)
	if n != 1 || problem != "" || err != nil {
		t.Fatal(n, problem, err)
	}
	MustRegister(app, Config{})
	if err := app.Bootstrap(); err == nil {
		t.Fatal("legacy values must not stay unprotected without a key")
	}
	t.Setenv("NB_CRYPT_KEY", strings.Repeat("4a", 32))
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := app.DB().Select("diff").From(CollectionName).Row(&raw); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(raw, `"enc:v2:`) || strings.Contains(raw, "historical") {
		t.Fatal("legacy values were not sealed")
	}
	n, after, problem, err := Verify(app)
	if n != 1 || after != head || problem != "" || err != nil {
		t.Fatal("audit chain changed", n, problem, err)
	}
}
