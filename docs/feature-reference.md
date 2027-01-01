# NovaBase feature reference

Start with the [README control-plane tour](../README.md#control-plane-tour) for examples, clips and hosting setup. This index maps capabilities to source and operating surfaces. Some features are opt-in or require external credentials; review the linked setup before enabling them. Endpoint examples use placeholders, and administrative examples are intended for your own instance only.

| Feature | What it does | Code | How to use it |
| --- | --- | --- | --- |
| Audit log | Append-only record of every create, update and delete, with actor, IP and a field diff | `plugins/audit` | Read the `_nb_audit` collection as superuser |
| API keys | Per-client keys with their own rate limits and instant revoke | `plugins/apikeys` | `/api/novabase/keys`, send `X-API-Key`, start with `--requireApiKey` to enforce |
| Agent hooks | Signed webhooks or AI agent calls when records change, with retries and a delivery log | `plugins/agenthooks` | `_nb_hooks` and `_nb_hook_deliveries` collections |
| Event rules | JSON patterns (exact, prefix, suffix, wildcard, numeric ranges, anything-but, exists, $or, array and nested matching) that make a hook fire only for matching changes, including the old record on updates | `tools/eventrules`, `pattern` field of `_nb_hooks` | `POST /api/novabase/rules/test` |
| Agent action policy | Per API key policy on every MCP tool call: allow, deny or require human approval per tool and collection, hourly call cap, single-use approvals, every decision in the audit log | `plugins/agentpolicy`, `policy` field of `_nb_api_keys` | `/api/novabase/approvals` |
| Tamper-evident audit | Every audit entry carries a sequence number and a hash over its content and the previous hash (HMAC with `NB_AUDIT_KEY`), verified on demand | `plugins/audit` | `GET /api/novabase/audit/verify` |
| Passkeys | [Opt-in discoverable WebAuthn for app users](passkeys.md) | `plugins/passkeys`, browser SDK | Studio → Auth settings |
| Passwordless sign-in | Opt-in [email magic links and SMS login](passwordless-sign-in.md), plus built-in Slack OAuth | `plugins/passwordless`, `tools/auth` | `/api/novabase/passwordless/{collection}` |
| SQLite replica and extensions | [Read-only snapshot CLI](sqlite-replica.md) and [embedded SQLite functions](sqlite-extensions.md) | `plugins/sqlitereplica`, `core` | `novabase replica`, `nb_sha256`, `nb_lower` |
| Point-in-time recovery | [Embedded local SQLite WAL archive and verified offline copy](point-in-time-recovery.md) | `plugins/pitr` | Studio → Backups → Point-in-time recovery |
| Owner recovery | [Isolated recovery screen, owner proof and rescue snapshots](owner-recovery.md) | `core`, `plugins/recovery` | `novabase health`, `novabase recovery`, `/_/recovery` |
| SQLite recovery checks | [Migration rehearsal and backup verification](sqlite-recovery.md) | `plugins/recovery` | `novabase rehearse-migrations`, `novabase verify-backup` |
| Backup encryption | [Opt-in, owner-chosen encryption of backups](backup-encryption.md) | `plugins/backupcrypt`, `tools/seal` | `NOVABASE_BACKUP_ENCRYPTION`, `novabase encryption` |
| File encryption | [Opt-in, owner-chosen encryption of uploaded files](file-encryption.md) | `plugins/filecrypt`, `tools/sealedfs` | `NOVABASE_FILE_ENCRYPTION` |
| External key managers | [Vault, AWS, Google and Azure keys for backups and files](external-keys.md) | `tools/kms` | `NOVABASE_BACKUP_KMS_KEY`, `NOVABASE_FILE_KMS_KEY` |
| Post-quantum backups | [Hybrid recipient keys and signatures](post-quantum.md) | `tools/seal`, `tools/signed` | `NOVABASE_BACKUP_RECIPIENT`, `NOVABASE_BACKUP_SIGN_KEY`, `NOVABASE_BACKUP_VERIFY_KEY` |
| Durable record webhooks | [SQLite transactional deliveries](sqlite-record-webhooks.md) | `plugins/agenthooks`, `plugins/queues` | Stable signed delivery IDs |
| Change data capture | [SQLite-level change feed, Turbo Engine X100](change-data-capture.md) | `plugins/cdc` | Off until `NOVABASE_CDC` is set |
| Instance sync | [Two-instance active/active replication](instance-sync.md) | `plugins/instancesync` | Off until `NOVABASE_INSTANCE_SYNC_CONFIG` is set |
| Live totals | [Counts and sums pushed over realtime, Turbo Engine X100](live-totals.md) | `plugins/livetotals` | Off until `NOVABASE_AGGREGATES` is set |
| Auto-numbers | [Server assigned order and invoice numbers](auto-numbers.md) | `core` | Per number field |
| Conditional batches | [Run a step only if an earlier one succeeded or failed](conditional-batches.md) | `apis` | Per request keys |
| SQLite performance advisor | [Measure SQLite filter reads and review index candidates](sqlite-advisor.md) | `plugins/sqliteadvisor` | Studio → Operate → SQLite advisor |
| Request traces | [Follow sampled HTTP, functions and durable webhook attempts locally](request-traces.md) | `plugins/requesttrace` | Studio → Operate → Request traces |
| Collection aggregates | [Compute app-facing counts and numeric metrics within list rules](aggregates.md) | `apis/record_aggregate.go` | API reference → Aggregates |
| Prompt regression tests | [Compare pinned prompt versions with saved render and JSON replay checks](prompt-regressions.md) | `plugins/prompts` | Studio → Extend → Prompt tests |
| App inbox | [Private persistent notifications with unread state and realtime refresh](app-inbox.md) | `plugins/inbox`, browser module | Studio → Access → App inbox |
| Web push | [Durable device outbox, standards-based Web Push, and optional transports](web-push.md) | `plugins/push`, service worker and browser module | Studio → Access → Projects |
| Crash reports | [Grouped client crash and error reporting](crash-reports.md) | `plugins/crash`, browser module | Studio → Operate → Crash reports |
| Product analytics | [Privacy-friendly events, funnels and weekly retention](analytics.md) | `plugins/analytics`, browser module | Studio → Operate → Analytics |
| S3 endpoint | [S3-compatible object storage (SigV4, multipart, ranges)](s3-endpoint.md) | `plugins/s3` | Studio → Access → S3 endpoint |
| CSV/JSON import | [Import files with column mapping, dry run and rollback](data-import.md) | `plugins/imports` | Studio → Build → Import |
| Record auto-expiry | [TTL rules delete rows when a date field passes](record-ttl.md) | `plugins/ttl` | Studio → Build → Auto-expiry |
| Remote config + A/B tests | [Versioned JSON config and sticky experiments with metrics](remote-config.md) | `plugins/remoteconfig`, browser module | Studio → Operate → Remote config |
| Field encryption | [AES-256-GCM per-field encryption at rest](field-encryption.md) | `plugins/fieldcrypt` | Studio → Access → Field encryption |
| Record history + drafts | [Version snapshots with restore and draft/publish](record-history.md) | `plugins/revisions` | Studio → Build → History |
| Live queries | [Stable sorted and limited first-page subscriptions](live-queries.md) | `plugins/livequery`, browser module | Studio → Operate → Live queries |
| Geo search | [Nearby search over geoPoint fields with distances](geo.md) | `plugins/geo`, browser module | Studio → Operate → Geo search |
| Session management | [List and revoke login sessions](sessions.md) | `plugins/sessions`, browser module | Studio → Access → Sessions |
| Anonymous auth | [Guest sign-in with verified email upgrade](anonymous-auth.md) | `plugins/anonymousauth`, browser module | Studio → Access → Anonymous auth |
| IP firewall | [Allow and deny API and Studio traffic by network](ip-firewall.md) | `plugins/ipfirewall` | Studio → Access → IP firewall |
| Schema change plans | [Review Git-to-live differences without applying them](schema-change-plans.md) | `plugins/schemaplan` | Studio → Schema change plan, `novabase schema-plan` |
| Typed SDK generation | [TypeScript models and CRUD client from a NovaBase collection export](typed-sdk.md) | `plugins/typedsdk` | Studio → API reference or `novabase sdk-ts` |
| OpenAPI export | [Version and check collection record contracts](openapi.md) | `plugins/openapispec` | `novabase openapi export`, `novabase openapi check` |
| NovaWorkers, Stateful Rooms and Worker Rollouts | [Scoped JS, durable room state and staged code versions](novaworkers.md) | `plugins/novaworkers` | Studio → Extend → NovaWorkers |
| Calls, media forwarding and call relay | [Private browser rooms, an embedded WebRTC SFU and authenticated TURN](calls.md); [planned starter templates](calls/templates.md) | `tools/calls` | Studio → Operate → Calls |
| NovaTunnel | [Outbound connector and dedicated self-hosted HTTPS relay](novatunnel.md) | `plugins/novatunnel` | `novabase tunnel` |
| Mail Hooks | [Inbound SMTP to durable NovaFunction jobs](mail-hooks.md) | `plugins/mailhooks` | Studio → Extend → Tunnel and mail |
| Streams and guards | [Redacted log streaming, API contract checks and script inventory and enforcement](native-streams-and-guards.md) | `plugins/logstreams`, `plugins/contractguard`, `plugins/scriptguard` | Studio → Operate → Streams and guards |
| App request policy | [App firewall, rule simulator, service JWT gates and observed API inventory](request-policy.md) | `plugins/requestpolicy` | Studio → Access → Request policy |
| Real-user speed | [Opt-in same-origin performance measurements and aggregate percentile estimates](real-user-speed.md) | `plugins/realspeed` | Studio → Operate → Real-user speed |
| S3 object lifecycle | [Disabled-by-default age and prefix storage cleanup with preview](s3-endpoint.md) | `plugins/s3` | Studio → Access → Storage lifecycle |
| Frontend deploys and web rules | [Immutable static releases, verified custom domains, true branded 404s, route cache, redirects, and image presets](frontend-deploys.md) | `plugins/webplatform` | Studio → Build → Frontend deploys |
| File version history | [Local single-file history and restore](local-file-versions.md) | `plugins/fileversions` | Opt-in and retains up to ten previous versions |
| Realtime toolkit | [Live config, connection leases, local triggers, foreground campaigns, and telemetry](realtime-upgrades.md) | SQLite and native realtime | Studio → Operate, Access, Extend |
| Offline sync | [Online/offline watch and atomic revision-checked change sets](offline-sync.md) | `plugins/offlinesync`, browser SDK | Configure up to 16 base collections |
| Browser database | [SQL on the device over local copies, online or offline](browser-database.md) | `ui/public/novabase/local-db.mjs` | `/_/novabase/local-db.mjs` |
| PostgreSQL clients | [Read-only access over the PostgreSQL wire protocol](postgres-wire.md) | `plugins/pgwire` | Off until `NOVABASE_PGWIRE` is set; superusers only |
| Reactive queries | [Saved SQL that pushes new rows when they change](reactive-queries.md) | `plugins/reactive` | Studio → Operate → Reactive queries |
| Vector buckets | Separate, owner-scoped [vector storage and search](vector-buckets.md) | `plugins/vectorbuckets` | `/api/novabase/vector-buckets` |
| Teams and workspaces | [Tenant-scoped JSON documents, private files and team roles](workspaces.md) | `plugins/workspaces` | Studio → Workspaces |
| Policy test matrix | [Test access rules against real CRUD routes with synthetic fixtures](policy-test-matrix.md) | `plugins/policytest` | Studio → Policy tests, `novabase policy-test MATRIX` |
| Policy templates and roles | [Reviewable collection rules and managed role assignments](policy-templates.md) | `plugins/policies` | `/api/novabase/policy-templates`, `_nb_roles` |
| Presence | Authenticated who-is-online with [room access rules](presence.md) | `plugins/presence` | `GET /api/novabase/presence/{room}`, subscribe to `novabase/presence/{room}` |
| Full-text search | [BM25, phrase and field search with transactional indexes](full-text-search.md) | `plugins/fts` | `GET /api/novabase/search/{collection}?q=term` |
| NovaFunctions | JavaScript endpoints in the embedded VM with auth levels, timeouts and hot reload | `plugins/functions` | Put `name.js` in `pb_functions/`, call `/api/novabase/fn/{name}` |
| Function egress allowlist | `// @egress host,*.suffix` header limits which hosts a function can reach with `$http.send`; `none` blocks all | `plugins/functions` | Blocked calls fail with a clear error |
| Encrypted secrets | AES-256-GCM secrets store, master key from `NB_SECRETS_KEY` (never in the database), names only in the API, exposed to a function only if it lists it in `// @secrets A,B` | `plugins/functions` | `PUT/GET/DELETE /api/novabase/secrets` |
| Queues | Durable jobs with retries, backoff, dead-letter, delay, priority and dedupe | `plugins/queues` | `_nb_queues`, `_nb_jobs`, `POST /api/novabase/queues/{name}/enqueue` |
| Durable workflows | [Checkpointed NovaFunctions, queues, timers and approvals](durable-workflows.md) | `plugins/workflows` | Studio → Workflows |
| Broadcast | Pub/sub over SSE with per-channel rules, retry-safe publish, SQLite record routing, and [cursor-based reconnect recovery](broadcast-recovery.md) | `plugins/broadcast` | `_nb_channels`, subscribe to `broadcast/{channel}`, `POST /api/novabase/broadcast/{channel}` |
| Vector search | Cosine, dot or L2 search on a vector field, optional auto-embedding and [angular indexing](vector-angular-index.md) | `plugins/vector` | `_nb_vector_fields`, `POST /api/novabase/vector/{collection}/search` |
| Hybrid search | Full-text (BM25) and vector rankings fused with Reciprocal Rank Fusion, weights, per-ranker rank in the response, listRule enforced | `plugins/hybrid` | `POST /api/novabase/hybrid/{collection}` |
| MCP server | Collection-allowlisted API key plus non-superuser token; normal record rules govern access | `plugins/mcp` | `novabase mcp` (stdio) or `POST /api/novabase/mcp`; see [security upgrade](security-upgrade.md) |
| AI proxy | OpenAI-compatible chat proxy with server-side provider keys, per-key rate limits, daily token budgets, streaming and usage logged to the audit log | `plugins/aiproxy` | `POST /api/novabase/ai/chat`, `_nb_ai_providers`, `_nb_ai_usage` |
| AI guardrails | Per-provider rules checked before the call: PII detection with block or redact (emails, phones, SSNs, Luhn-checked cards, API keys), size cap, blocklist, regex tripwires (block or flag) on prompts and complete answers (`stream=false` when output rules are configured), plus a trace log that stores rule names and counts, never prompt text | `plugins/aiproxy`, `guardrails` field of `_nb_ai_providers` | `GET /api/novabase/ai/traces` |
| Prompt library | Versioned prompt templates with {{variables}}, defaults, pinned versions, fetched or rendered by name | `plugins/prompts` | `POST /api/novabase/prompts/{name}`, `POST /api/novabase/prompts/{name}/render` |
| Feed pipeline | Ranked per-user feeds: candidate sources, filters (seen, age, own, muted authors and words), scorers (recency, engagement, field), diversity cap, engagement events | `plugins/feeds` | `GET /api/novabase/feeds/{name}/items`, `POST .../events`, `/api/novabase/feed/mutes` |
| Plugin Hub | JSON catalog of NovaFunctions with install, update, sha256 check and a superuser confirmation that echoes the hash | `plugins/hub` | `GET /api/novabase/hub/catalog`, `POST /api/novabase/hub/install` (set `NB_HUB_CATALOG`) |
| Python client | Official client, sync and async, typed pydantic models, one error type | `clients/python` | `pip install ./clients/python` |
| Login throttling | Per-IP lockout after repeated failed logins, no captcha | `plugins/authguard` | On by default, `--authMaxFailures`, `--authLockoutSec`, `GET /api/novabase/authguard` |
| Resumable uploads | tus 1.0.0 uploads for large files, resume after a drop, attach to a record | `plugins/uploads` | `POST /api/novabase/uploads`, `.../{id}/attach` |
| Scheduled S3 backups | Cron backups to any S3-compatible bucket with pruning | Built in, Settings, Backups | Set cron and S3 in the admin UI |
| Dashboard | Glass dashboard page with request, error and latency charts, row counts, database size, API keys, hooks, audit log and queues | `ui/src/novabase`, `plugins/stats` | Open `/_/#/novabase`, data from `GET /api/novabase/stats` |
| Log monitors | Track logged HTTP 5xx thresholds, recovery and opt-in notification delivery | `plugins/logmonitors` | [Studio → Observability](log-monitors.md) |
| Feature flags | Publish versioned Boolean flags, stable percentage rollouts and rollbacks | `plugins/featureflags` | [Studio → Feature flags](feature-flags.md) |
| Local integration tests | Repeatable auth rules, realtime, flags and monitor checks against an isolated test server | `examples/local-testing` | [Run the example](../examples/local-testing/README.md) |
| One-command deploy | Docker, Compose, Fly.io, Render, Koyeb and a VM installer | `Dockerfile`, `deploy/` | [Verified Linux installer](linux-install.md) or [`./deploy/deploy.sh docker`](docker.md) |
| Glass admin UI | Frosted glass dashboard, light and dark, phone friendly | `ui/src/css/novaglass.css` | Open `/_/` |

## Further reading

- [Hosted feature prerequisites](../README.md#what-you-need-to-host-it)
- [Run the local integration examples](../examples/local-testing/README.md)
- [Read throughput benchmark](turbo-benchmark.md) and [write benchmark](turbo-write-benchmark.md)
