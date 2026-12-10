package stats

import (
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/core"
)

func TestFeatureStatusReportsConfigWithoutValues(t *testing.T) {
	t.Setenv("NB_SECRETS_KEY", "super-secret-value")
	t.Setenv("NOVABASE_OFFLINE_SYNC", "notes:title")
	t.Setenv("NOVABASE_FILE_VERSION_FIELD", "notes.attachment")
	t.Setenv("NB_HUB_CATALOG", "")
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })

	got := featureStatus(app)
	cfg := got["config"].(map[string]any)
	if cfg["secrets_key"] != true || cfg["hub_catalog"] != false || cfg["offline_sync"] != "notes:title" {
		t.Fatalf("unexpected config: %v", cfg)
	}
	if cfg["file_versions_ready"] != false || cfg["offline_sync_ready"] != false {
		t.Fatalf("missing collection reported ready: %v", cfg)
	}
	collection := core.NewBaseCollection("notes")
	collection.Fields.Add(&core.TextField{Name: "title"}, &core.FileField{Name: "attachment", MaxSelect: 1})
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}
	cfg = featureStatus(app)["config"].(map[string]any)
	if cfg["file_versions_ready"] != true || cfg["offline_sync_ready"] != true {
		t.Fatalf("eligible configuration reported unavailable: %v", cfg)
	}
	collection.Fields.GetByName("title").SetHidden(true)
	collection.Fields.GetByName("attachment").(*core.FileField).MaxSelect = 2
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}
	cfg = featureStatus(app)["config"].(map[string]any)
	if cfg["file_versions_ready"] != false || cfg["offline_sync_ready"] != false {
		t.Fatalf("unsupported field reported ready: %v", cfg)
	}

	for _, v := range cfg {
		if s, ok := v.(string); ok && s == "super-secret-value" {
			t.Fatal("secret value leaked into the status")
		}
	}
	counts := got["counts"].(map[string]any)
	if _, ok := counts["api_keys"]; !ok {
		t.Fatalf("missing counts: %v", counts)
	}
}
