package stats

import (
	"testing"

	"github.com/segz7448/novabase"
)

func TestFeatureStatusReportsConfigWithoutValues(t *testing.T) {
	t.Setenv("NB_SECRETS_KEY", "super-secret-value")
	t.Setenv("NOVABASE_OFFLINE_SYNC", "notes:title")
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
