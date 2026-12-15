package stats

import (
	"net/http"
	"os"
	"strings"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fileversions"
	"github.com/segz7448/novabase/plugins/offlinesync"
)

// featureCollections are the collections whose row counts the Studio platform
// map shows. A missing collection means its plugin is not registered.
var featureCollections = map[string]string{
	"ai_providers": "_nb_ai_providers", "ai_traces": "_nb_ai_traces", "api_keys": "_nb_api_keys",
	"hooks": "_nb_hooks", "hook_deliveries": "_nb_hook_deliveries", "queues": "_nb_queues", "jobs": "_nb_jobs",
	"prompts": "_nb_prompts", "feeds": "_nb_feeds", "vector_fields": "_nb_vector_fields",
	"log_monitors": "_nb_log_monitors", "approvals": "_nb_approvals", "roles": "_nb_roles",
	"role_assignments": "_nb_role_assignments", "secrets": "_nb_secrets", "broadcast_channels": "_nb_channels",
	"broadcast_routes": "_nb_broadcast_routes", "presence_rooms": "_nb_presence_rooms",
	"hub_installed":      "_nb_hub_installed",
	"push_subscriptions": "_nb_push_subscriptions", "push_deliveries": "_nb_push_deliveries",
	"crash_groups": "_nb_crash_groups", "crash_events": "_nb_crash_events",
	"analytics_events": "_nb_analytics_events",
	"s3_keys":          "_nb_s3_keys", "s3_objects": "_nb_s3_objects",
}

// featureStatus reports which optional features are configured and how much
// data each holds. It never returns a secret, only whether one is set.
func featureStatus(app core.App) map[string]any {
	counts := map[string]any{}
	for key, name := range featureCollections {
		if _, err := app.FindCachedCollectionByNameOrId(name); err != nil {
			counts[key] = nil
			continue
		}
		var n int
		if err := app.DB().Select("count(*)").From(name).Row(&n); err != nil {
			counts[key] = nil
			continue
		}
		counts[key] = n
	}
	set := func(k string) bool { return strings.TrimSpace(os.Getenv(k)) != "" }
	syncSelection := os.Getenv("NOVABASE_OFFLINE_SYNC")
	versionSelection := os.Getenv("NOVABASE_FILE_VERSION_FIELD")
	return map[string]any{
		"config": map[string]any{
			"secrets_key":            set("NB_SECRETS_KEY"),
			"audit_key":              set("NB_AUDIT_KEY"),
			"hub_catalog":            set("NB_HUB_CATALOG"),
			"api_key_env":            set("NOVABASE_API_KEY"),
			"offline_sync":           syncSelection,
			"file_versions":          versionSelection,
			"offline_sync_ready":     offlinesync.ConfigurationReady(app, syncSelection),
			"file_versions_ready":    fileversions.ConfigurationReady(app, versionSelection),
			"sandbox_disabled":       set("NB_SANDBOX_DISABLE"),
			"s3_storage":             app.Settings().S3.Enabled,
			"response_cache_ttl_env": strings.TrimSpace(os.Getenv("NB_CACHE_TTL")),
		},
		"counts": counts,
	}
}

func handleFeatures(app core.App, e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(http.StatusOK, featureStatus(app))
}
