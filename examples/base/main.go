package main

import (
	"context"
	"log"
	"net/http"
	_ "net/http/pprof"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dop251/goja"
	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/cmd"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/agenthooks"
	"github.com/segz7448/novabase/plugins/agentpolicy"
	"github.com/segz7448/novabase/plugins/aiproxy"
	"github.com/segz7448/novabase/plugins/analytics"
	"github.com/segz7448/novabase/plugins/anonymousauth"
	"github.com/segz7448/novabase/plugins/apikeys"
	"github.com/segz7448/novabase/plugins/audit"
	"github.com/segz7448/novabase/plugins/authguard"
	"github.com/segz7448/novabase/plugins/backupcrypt"
	"github.com/segz7448/novabase/plugins/broadcast"
	"github.com/segz7448/novabase/plugins/cdc"
	"github.com/segz7448/novabase/plugins/connectors"
	"github.com/segz7448/novabase/plugins/contractguard"
	"github.com/segz7448/novabase/plugins/crash"
	"github.com/segz7448/novabase/plugins/featureflags"
	"github.com/segz7448/novabase/plugins/feeds"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"github.com/segz7448/novabase/plugins/filecrypt"
	"github.com/segz7448/novabase/plugins/fileversions"
	"github.com/segz7448/novabase/plugins/foreground"
	"github.com/segz7448/novabase/plugins/fts"
	"github.com/segz7448/novabase/plugins/functions"
	"github.com/segz7448/novabase/plugins/geo"
	"github.com/segz7448/novabase/plugins/hub"
	"github.com/segz7448/novabase/plugins/hybrid"
	"github.com/segz7448/novabase/plugins/imports"
	"github.com/segz7448/novabase/plugins/inbox"
	"github.com/segz7448/novabase/plugins/incremental"
	"github.com/segz7448/novabase/plugins/instancesync"
	"github.com/segz7448/novabase/plugins/ipfirewall"
	"github.com/segz7448/novabase/plugins/jsvm"
	"github.com/segz7448/novabase/plugins/livequery"
	"github.com/segz7448/novabase/plugins/livetelemetry"
	"github.com/segz7448/novabase/plugins/livetotals"
	"github.com/segz7448/novabase/plugins/logmonitors"
	"github.com/segz7448/novabase/plugins/logstreams"
	"github.com/segz7448/novabase/plugins/mcp"
	"github.com/segz7448/novabase/plugins/migratecmd"
	"github.com/segz7448/novabase/plugins/novatunnel"
	"github.com/segz7448/novabase/plugins/offlinesync"
	"github.com/segz7448/novabase/plugins/openapispec"
	"github.com/segz7448/novabase/plugins/passkeys"
	"github.com/segz7448/novabase/plugins/passwordless"
	"github.com/segz7448/novabase/plugins/pgwire"
	"github.com/segz7448/novabase/plugins/pitr"
	"github.com/segz7448/novabase/plugins/policies"
	"github.com/segz7448/novabase/plugins/policytest"
	"github.com/segz7448/novabase/plugins/presence"
	"github.com/segz7448/novabase/plugins/prompts"
	"github.com/segz7448/novabase/plugins/push"
	"github.com/segz7448/novabase/plugins/queues"
	"github.com/segz7448/novabase/plugins/reactive"
	"github.com/segz7448/novabase/plugins/realspeed"
	"github.com/segz7448/novabase/plugins/recordtriggers"
	"github.com/segz7448/novabase/plugins/recovery"
	"github.com/segz7448/novabase/plugins/remoteconfig"
	"github.com/segz7448/novabase/plugins/requestpolicy"
	"github.com/segz7448/novabase/plugins/requesttrace"
	"github.com/segz7448/novabase/plugins/revisions"
	"github.com/segz7448/novabase/plugins/s3"
	"github.com/segz7448/novabase/plugins/sandbox"
	"github.com/segz7448/novabase/plugins/schemaplan"
	"github.com/segz7448/novabase/plugins/scriptguard"
	"github.com/segz7448/novabase/plugins/sessions"
	"github.com/segz7448/novabase/plugins/sqliteadvisor"
	"github.com/segz7448/novabase/plugins/sqlitereplica"
	"github.com/segz7448/novabase/plugins/stats"
	"github.com/segz7448/novabase/plugins/ttl"
	"github.com/segz7448/novabase/plugins/turbo"
	"github.com/segz7448/novabase/plugins/typedsdk"
	"github.com/segz7448/novabase/plugins/uploads"
	"github.com/segz7448/novabase/plugins/vector"
	"github.com/segz7448/novabase/plugins/vectorbuckets"
	"github.com/segz7448/novabase/plugins/webplatform"
	"github.com/segz7448/novabase/plugins/workflows"
	"github.com/segz7448/novabase/plugins/workspaces"
	"github.com/segz7448/novabase/tools/calls"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/osutils"
)

func main() {
	// keep more warm database connections: under many concurrent requests the
	// default of 15 idle connections makes the pool open and close connections
	autoIndex := os.Getenv("NOVABASE_AUTO_INDEX") == "1"
	advisor := sqliteadvisor.New(os.Getenv("NOVABASE_SQLITE_ADVISOR") == "1" || autoIndex)
	advisor.AutoIndex = autoIndex
	advisor.Profile = os.Getenv("NOVABASE_QUERY_PROFILE") == "1"
	app := novabase.NewWithConfig(novabase.Config{
		DBConnect:        advisor.Connect,
		DefaultDev:       strings.HasPrefix(os.Args[0], os.TempDir()+"/go-build"),
		DataMaxIdleConns: 64,
		AuxMaxIdleConns:  8,
	})

	if err := core.EnableQuiet(app, os.Getenv); err != nil {
		log.Fatal(err)
	}
	core.InstallAndroidDNS(app)
	novatunnel.RegisterCommands(app.RootCmd)
	calls.RegisterEdgeCommand(app.RootCmd)

	// opt-in profiling endpoint, for example NB_PPROF=127.0.0.1:6060
	if addr := os.Getenv("NB_PPROF"); addr != "" {
		go func() { log.Println(http.ListenAndServe(addr, nil)) }()
	}

	// ---------------------------------------------------------------
	// Optional plugin flags:
	// ---------------------------------------------------------------

	var hooksDir string
	app.RootCmd.PersistentFlags().StringVar(
		&hooksDir,
		"hooksDir",
		"",
		"the directory with the JS app hooks",
	)

	var hooksWatch bool
	app.RootCmd.PersistentFlags().BoolVar(
		&hooksWatch,
		"hooksWatch",
		true,
		"auto restart the app on pb_hooks file change; it has no effect on Windows",
	)

	var hooksPool int
	app.RootCmd.PersistentFlags().IntVar(
		&hooksPool,
		"hooksPool",
		15,
		"the total prewarm goja.Runtime instances for the JS app hooks execution",
	)

	var migrationsDir string
	app.RootCmd.PersistentFlags().StringVar(
		&migrationsDir,
		"migrationsDir",
		"",
		"the directory with the user defined migrations",
	)

	var automigrate bool
	app.RootCmd.PersistentFlags().BoolVar(
		&automigrate,
		"automigrate",
		true,
		"enable/disable auto migrations",
	)

	var publicDir string
	app.RootCmd.PersistentFlags().StringVar(
		&publicDir,
		"publicDir",
		defaultPublicDir(),
		"the directory to serve static files",
	)

	var indexFallback bool
	app.RootCmd.PersistentFlags().BoolVar(
		&indexFallback,
		"indexFallback",
		true,
		"fallback the request to index.html on missing static path, e.g. when pretty urls are used with SPA",
	)

	var apiKeysRequired bool
	app.RootCmd.PersistentFlags().BoolVar(
		&apiKeysRequired,
		"requireApiKey",
		false,
		"require a valid X-API-Key header on every /api/ request",
	)

	app.RootCmd.ParseFlags(os.Args[1:])

	// ---------------------------------------------------------------
	// Plugins and hooks:
	// ---------------------------------------------------------------

	// per-client API keys with rate limiting (set Require to force keys on every /api/ call)
	apikeys.MustRegister(app, apikeys.Config{Require: apiKeysRequired})

	// webhooks and AI agent calls on any record change
	queues.MustRegister(app)
	agenthooks.MustRegister(app, agenthooks.Config{Durable: true})

	// who is online (realtime presence)
	presence.MustRegister(app)
	policies.MustRegister(app)
	policytest.Register(app, app.RootCmd)
	passwordlessConfig, err := passwordless.ConfigFromEnvironment(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	passwordlessConfig.ResolveSMS = connectors.ResolveTwilio
	if err := passwordless.Register(app, passwordlessConfig); err != nil {
		log.Fatal(err)
	}

	// Turbo Engine X100 change data capture (SQLite triggers, off until enabled)
	cdcRetention := 0
	if raw := os.Getenv("NOVABASE_CDC_RETENTION_DAYS"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 365 {
			log.Fatal("NOVABASE_CDC_RETENTION_DAYS must be 1-365")
		}
		cdcRetention = n
	}
	if err := cdc.Register(app, cdc.Config{Collections: os.Getenv("NOVABASE_CDC"), RetentionDays: cdcRetention, Before: os.Getenv("NOVABASE_CDC_BEFORE")}); err != nil {
		log.Fatal(err)
	}

	instancesync.RegisterCommands(app, app.RootCmd)
	if err := instancesync.Register(app, os.Getenv("NOVABASE_INSTANCE_SYNC_CONFIG")); err != nil {
		log.Fatal(err)
	}

	// full-text search (SQLite FTS5)
	fts.MustRegister(app)

	var functionsDir string
	app.RootCmd.PersistentFlags().StringVar(
		&functionsDir,
		"functionsDir",
		"",
		"the directory with the NovaFunctions .js files (default: pb_functions next to the data dir)",
	)
	functions.MustRegister(app, functions.Config{DirVar: &functionsDir})
	registerNovaWorkers(app)
	if err := registerMailHooks(app); err != nil {
		log.Fatal(err)
	}
	workflows.Register(app)
	if err := recordtriggers.Register(app); err != nil {
		log.Fatal(err)
	}
	workspaces.Register(app, os.Getenv("NOVABASE_WORKSPACE_SELF_CREATE") == "1")
	if err := passkeys.Register(app, os.Getenv("NOVABASE_PASSKEY_ORIGIN"), os.Getenv("NOVABASE_PASSKEY_COLLECTIONS")); err != nil {
		log.Fatal(err)
	}
	hub.MustRegister(app, hub.Config{FunctionsDir: func() string { return functionsDir }})

	// MCP server (HTTP and "novabase mcp" over stdio)
	mcp.MustRegister(app, app.RootCmd)

	var authMaxFailures, authWindowMin, authLockoutSec int
	var authGuardOff bool
	app.RootCmd.PersistentFlags().IntVar(&authMaxFailures, "authMaxFailures", 8, "failed logins per IP before a temporary lockout")
	app.RootCmd.PersistentFlags().IntVar(&authWindowMin, "authWindowMin", 10, "sliding window in minutes for counting failed logins")
	app.RootCmd.PersistentFlags().IntVar(&authLockoutSec, "authLockoutSec", 60, "first lockout in seconds (doubles on repeat, max 1h)")
	app.RootCmd.PersistentFlags().BoolVar(&authGuardOff, "authGuardOff", false, "disable per-IP login throttling")

	aiproxy.MustRegister(app)
	hybrid.MustRegister(app)
	agentpolicy.Register(app)
	turbo.MustRegister(app)
	sandbox.MustRegister(app)
	prompts.MustRegister(app)
	inbox.Register(app)
	push.Register(app)
	if err := connectors.Register(app); err != nil {
		log.Fatal(err)
	}
	crash.Register(app)
	analytics.Register(app)
	foreground.Register(app)
	livetelemetry.Register(app)
	realspeed.Register(app)
	s3.Register(app)
	imports.Register(app)
	ttl.Register(app)
	remoteconfig.Register(app)
	fieldcrypt.Register(app)
	revisions.Register(app)
	livequery.Register(app)
	reactiveEvery := 100 * time.Millisecond
	if os.Getenv("NOVABASE_QUIET") == "1" {
		reactiveEvery = time.Second
	}
	reactive.Register(app, reactiveEvery)
	geo.Register(app)
	sessions.Register(app)
	if err := ipfirewall.Register(app, ipfirewall.Config{Allow: os.Getenv("NOVABASE_IP_ALLOW"), Deny: os.Getenv("NOVABASE_IP_DENY"), TrustedProxies: os.Getenv("NOVABASE_IP_TRUSTED_PROXIES")}); err != nil {
		log.Fatal(err)
	}
	anonymousauth.Register(app, strings.TrimSpace(os.Getenv("NOVABASE_ANONYMOUS_COLLECTION")))
	feeds.MustRegister(app)
	featureflags.MustRegister(app)
	uploads.MustRegister(app)
	stats.MustRegister(app)
	if err := livetotals.Register(app, os.Getenv("NOVABASE_AGGREGATES")); err != nil {
		log.Fatal(err)
	}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if err := apis.BindRecordAggregates(e.Router, os.Getenv("NOVABASE_AGGREGATES")); err != nil {
			return err
		}
		return e.Next()
	})
	traceRate := 0
	if raw := os.Getenv("NOVABASE_TRACE_PERCENT"); raw != "" {
		n, parseErr := strconv.Atoi(raw)
		if parseErr != nil {
			log.Fatal("NOVABASE_TRACE_PERCENT must be 0-100")
		}
		traceRate = n
	}
	if err := requesttrace.Register(app, traceRate); err != nil {
		log.Fatal(err)
	}
	logmonitors.MustRegister(app)
	if err := logstreams.Register(app, os.Getenv("NOVABASE_LOG_STREAM_ENDPOINTS")); err != nil {
		log.Fatal(err)
	}

	// per-IP login throttling (no captcha)
	authguard.MustRegister(app, authguard.Config{Late: func(c *authguard.Config) {
		c.MaxFailures = authMaxFailures
		c.Window = time.Duration(authWindowMin) * time.Minute
		c.Lockout = time.Duration(authLockoutSec) * time.Second
		c.Disabled = authGuardOff
	}})

	// vector similarity search
	vector.MustRegister(app)
	vectorbuckets.Register(app)
	sqlitereplica.Register(app, app.RootCmd)
	sqlitereplica.RegisterBranch(app, app.RootCmd)
	incremental.Register(app, app.RootCmd)
	if err := backupcrypt.Register(app, app.RootCmd); err != nil {
		log.Fatal(err)
	}
	if err := filecrypt.Register(app); err != nil {
		log.Fatal(err)
	}
	recovery.Register(app, app.RootCmd)
	recovery.RegisterOwner(app, app.RootCmd, novabase.Version)
	pitr.Register(app, app.RootCmd, os.Getenv("NOVABASE_PITR_DIR"))
	openapispec.Register(app.RootCmd)
	contractguard.Register(app)
	scriptguard.Register(app)
	if err := requestpolicy.Register(app, requestpolicy.Config{
		PolicyFile:  os.Getenv("NOVABASE_REQUEST_POLICY"),
		OpenAPIFile: os.Getenv("NOVABASE_DISCOVERY_OPENAPI"),
		Evaluators: []requestpolicy.NamedEvaluator{{Name: "frontend", Evaluate: func(ctx context.Context, s requestpolicy.Sample) (any, error) {
			if s.Site == "" {
				return map[string]string{"status": "not_applicable"}, nil
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			rule, err := webplatform.EvaluatePath(app, s.Site, s.SitePath, s.Query)
			if err != nil {
				return nil, err
			}
			result := map[string]any{"redirectCode": rule.RedirectCode, "redirectTo": rule.RedirectTo, "nominalCacheTTL": rule.CacheTTL, "cacheDecision": "bypass"}
			if rule.CacheTTL > 0 && (s.Method == http.MethodGet || s.Method == http.MethodHead) && len(s.Query) == 0 && s.Headers.Get("Authorization") == "" && s.Headers.Get("Cookie") == "" && s.Headers.Get("X-Api-Key") == "" && !strings.Contains(s.Headers.Get("Cache-Control"), "no-cache") && !strings.Contains(s.Headers.Get("Cache-Control"), "no-store") {
				result["cacheDecision"] = "eligible_subject_to_asset_and_security_policy"
			}
			if s.Query.Get("variant") != "" && rule.CacheTTL > 0 {
				result["imageVariantEligibility"] = "depends_on_saved_preset_and_effective_request"
			}
			return result, nil
		}}},
	}); err != nil {
		log.Fatal(err)
	}
	typedsdk.Register(app, app.RootCmd)
	schemaplan.Register(app, app.RootCmd)
	advisor.Register(app)
	if err := offlinesync.Register(app, os.Getenv("NOVABASE_OFFLINE_SYNC")); err != nil {
		log.Fatal(err)
	}
	if err := pgwire.Register(app, pgwire.Config{
		Address:  os.Getenv("NOVABASE_PGWIRE"),
		CertFile: os.Getenv("NOVABASE_PGWIRE_CERT"),
		KeyFile:  os.Getenv("NOVABASE_PGWIRE_KEY"),
	}); err != nil {
		log.Fatal(err)
	}
	if err := fileversions.Register(app, os.Getenv("NOVABASE_FILE_VERSION_FIELD")); err != nil {
		log.Fatal(err)
	}

	// pub/sub channels with per-channel rules
	broadcast.MustRegister(app)

	// audit log of every record change
	audit.MustRegister(app, audit.Config{})

	// load jsvm (pb_hooks and pb_migrations)
	jsvm.MustRegister(app, jsvm.Config{
		OnInit: func(vm *goja.Runtime) {
			_ = vm.Set("$connectors", map[string]any{
				"sendTelegram":        func(text string) error { return connectors.SendTelegram(context.Background(), app, text) },
				"startSenderWorkflow": func(email string) error { return connectors.StartSenderWorkflow(context.Background(), app, email) },
			})
		},
		MigrationsDir: migrationsDir,
		HooksDir:      hooksDir,
		HooksWatch:    hooksWatch,
		HooksPoolSize: hooksPool,
	})

	// migrate command (with js templates)
	migratecmd.MustRegister(app, app.RootCmd, migratecmd.Config{
		TemplateLang: migratecmd.TemplateLangJS,
		Automigrate:  automigrate,
		Dir:          migrationsDir,
	})

	// No network or filesystem update is allowed without a signed release channel.
	app.RootCmd.AddCommand(cmd.NewDisabledUpdateCommand())

	if err := webplatform.Register(app, os.Getenv("NOVABASE_FRONTEND_HOST")); err != nil {
		log.Fatal(err)
	}

	// static route to serves files from the provided public dir
	// (if publicDir exists and the route path is not already defined)
	app.OnServe().Bind(&hook.Handler[*core.ServeEvent]{
		Func: func(e *core.ServeEvent) error {
			if !e.Router.HasRoute(http.MethodGet, "/{path...}") {
				e.Router.GET("/{path...}", scriptguard.Static(os.DirFS(publicDir), indexFallback, "public"))
			}

			return e.Next()
		},
		Priority: 999, // execute as latest as possible to allow users to provide their own route
	})

	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}

// the default pb_public dir location is relative to the executable
func defaultPublicDir() string {
	if osutils.IsProbablyGoRun() {
		return "./pb_public"
	}

	return filepath.Join(os.Args[0], "../pb_public")
}
