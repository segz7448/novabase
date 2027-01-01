package fieldcrypt_test

import (
	"context"
	"strings"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"github.com/segz7448/novabase/plugins/incremental"
)

func TestMaterializedGroupAndProtectionCannotOverlap(t *testing.T) {
	t.Setenv("NB_CRYPT_KEY", strings.Repeat("7a", 32))
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	fieldcrypt.Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer app.ClearBootstrap()
	col := core.NewBaseCollection("fixture_buckets")
	col.Fields.Add(&core.TextField{Name: "label"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(col)
	r.Set("label", "test value")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := incremental.Create(ctx, app, "groups", col.Id, "label"); err != nil {
		t.Fatal(err)
	}
	if err := fieldcrypt.EnrollRequired(app, col.Name, "label"); err == nil {
		t.Fatal("protection overlapped a plaintext view")
	}
	if err := incremental.Drop(ctx, app, "groups"); err != nil {
		t.Fatal(err)
	}
	if err := fieldcrypt.EnrollRequired(app, col.Name, "label"); err != nil {
		t.Fatal(err)
	}
	if _, err := incremental.Create(ctx, app, "groups", col.Id, "label"); err == nil {
		t.Fatal("protected value was indexed")
	}
}
