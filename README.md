<p align="center">
  <img src="assets/novabase-banner.jpg" alt="NovaBase - open source backend in 1 file" width="100%">
</p>

# NovaBase

NovaBase is an open source Go backend in a single executable: embedded SQLite database with realtime subscriptions, built-in auth and file storage, an admin dashboard UI and a REST-ish API.

## License and attribution
![Nova Inc. animated logo](https://raw.githubusercontent.com/segz7448/NASL/main/assets/nova-inc-logo.svg)

Licensed under the Nova All-purpose Software License (NASL), Version 1.0

NASL 1.0 applies to NovaBase's original code. The downloads include the original notices for inherited code and third-party components.

See [LICENSE](LICENSE) for NASL 1.0, [LICENSE.md](LICENSE.md) for the inherited license, and [NOTICE](NOTICE) for how they apply. The inherited notices, documentation and history are retained.

## What is in the box

| Part | What it is | Where |
| --- | --- | --- |
| Core | App, collections, records, hooks, migrations | `core/`, `apis/`, `forms/` |
| Database | Embedded SQLite, realtime subscriptions | `core/`, `tools/` |
| Admin UI | Glass dashboard, prebuilt and embedded in the binary | `ui/` |
| JS VM | Extend with JavaScript hooks and migrations | `plugins/jsvm/` |
| Migrations | Go and JS migration commands | `plugins/migratecmd/` |
| Example app | The prebuilt executable entry point | `examples/base/main.go` |

## NovaBase features

The features below are built into the one binary. The table points to their code and how to use them.

| Feature | What it does | Code | How to use it |
| --- | --- | --- | --- |
| Audit log | Append-only record of every create, update and delete, with actor, IP and a field diff | `plugins/audit` | Read the `_nb_audit` collection as superuser |
| API keys | Per-client keys with their own rate limits and instant revoke | `plugins/apikeys` | `/api/novabase/keys`, send `X-API-Key`, start with `--requireApiKey` to enforce |
| Agent hooks | Signed webhooks or AI agent calls when records change, with retries and a delivery log | `plugins/agenthooks` | `_nb_hooks` and `_nb_hook_deliveries` collections |
| Event rules | JSON patterns (exact, prefix, suffix, wildcard, numeric ranges, anything-but, exists, $or, array and nested matching) that make a hook fire only for matching changes, including the old record on updates | `tools/eventrules`, `pattern` field of `_nb_hooks` | `POST /api/novabase/rules/test` |
| Agent action policy | Per API key policy on every MCP tool call: allow, deny or require human approval per tool and collection, hourly call cap, single-use approvals, every decision in the audit log | `plugins/agentpolicy`, `policy` field of `_nb_api_keys` | `/api/novabase/approvals` |
| Tamper-evident audit | Every audit entry carries a sequence number and a hash over its content and the previous hash (HMAC with `NB_AUDIT_KEY`), verified on demand | `plugins/audit` | `GET /api/novabase/audit/verify` |
| Passkeys | [Opt-in discoverable WebAuthn for app users](docs/passkeys.md) | `plugins/passkeys`, browser SDK | Studio → Auth settings |
| Passwordless sign-in | Opt-in [email magic links and SMS login](docs/passwordless-sign-in.md), plus built-in Slack OAuth | `plugins/passwordless`, `tools/auth` | `/api/novabase/passwordless/{collection}` |
| SQLite replica and extensions | [Read-only snapshot CLI](docs/sqlite-replica.md) and [embedded SQLite functions](docs/sqlite-extensions.md) | `plugins/sqlitereplica`, `core` | `novabase replica`, `nb_sha256`, `nb_lower` |
| Point-in-time recovery | [Embedded local SQLite WAL archive and verified offline copy](docs/point-in-time-recovery.md) | `plugins/pitr` | Studio → Backups → Point-in-time recovery |
| SQLite recovery checks | [Migration rehearsal and backup verification](docs/sqlite-recovery.md) | `plugins/recovery` | `novabase rehearse-migrations`, `novabase verify-backup` |
| Durable record webhooks | [SQLite transactional deliveries](docs/sqlite-record-webhooks.md) | `plugins/agenthooks`, `plugins/queues` | Stable signed delivery IDs |
| SQLite performance advisor | [Measure SQLite filter reads and review index candidates](docs/sqlite-advisor.md) | `plugins/sqliteadvisor` | Studio → Operate → SQLite advisor |
| Request traces | [Follow sampled HTTP, functions and durable webhook attempts locally](docs/request-traces.md) | `plugins/requesttrace` | Studio → Operate → Request traces |
| Collection aggregates | [Compute app-facing counts and numeric metrics within list rules](docs/aggregates.md) | `apis/record_aggregate.go` | API reference → Aggregates |
| Prompt regression tests | [Compare pinned prompt versions with saved render and JSON replay checks](docs/prompt-regressions.md) | `plugins/prompts` | Studio → Extend → Prompt tests |
| App inbox | [Private persistent notifications with unread state and realtime refresh](docs/app-inbox.md) | `plugins/inbox`, browser module | Studio → Access → App inbox |
| Web push | [Durable device outbox, standards-based Web Push, and optional transports](docs/web-push.md) | `plugins/push`, service worker and browser module | Studio → Access → Projects |
| Crash reports | [Grouped client crash and error reporting](docs/crash-reports.md) | `plugins/crash`, browser module | Studio → Operate → Crash reports |
| Product analytics | [Privacy-friendly events, funnels and weekly retention](docs/analytics.md) | `plugins/analytics`, browser module | Studio → Operate → Analytics |
| S3 endpoint | [S3-compatible object storage (SigV4, multipart, ranges)](docs/s3-endpoint.md) | `plugins/s3` | Studio → Access → S3 endpoint |
| CSV/JSON import | [Import files with column mapping, dry run and rollback](docs/data-import.md) | `plugins/imports` | Studio → Build → Import |
| Record auto-expiry | [TTL rules delete rows when a date field passes](docs/record-ttl.md) | `plugins/ttl` | Studio → Build → Auto-expiry |
| Remote config + A/B tests | [Versioned JSON config and sticky experiments with metrics](docs/remote-config.md) | `plugins/remoteconfig`, browser module | Studio → Operate → Remote config |
| Field encryption | [AES-256-GCM per-field encryption at rest](docs/field-encryption.md) | `plugins/fieldcrypt` | Studio → Access → Field encryption |
| Record history + drafts | [Version snapshots with restore and draft/publish](docs/record-history.md) | `plugins/revisions` | Studio → Build → History |
| Live queries | [Stable sorted and limited first-page subscriptions](docs/live-queries.md) | `plugins/livequery`, browser module | Studio → Operate → Live queries |
| Geo search | [Nearby search over geoPoint fields with distances](docs/geo.md) | `plugins/geo`, browser module | Studio → Operate → Geo search |
| Session management | [List and revoke login sessions](docs/sessions.md) | `plugins/sessions`, browser module | Studio → Access → Sessions |
| Anonymous auth | [Guest sign-in with verified email upgrade](docs/anonymous-auth.md) | `plugins/anonymousauth`, browser module | Studio → Access → Anonymous auth |
| IP firewall | [Allow and deny API and Studio traffic by network](docs/ip-firewall.md) | `plugins/ipfirewall` | Studio → Access → IP firewall |
| Schema change plans | [Review Git-to-live differences without applying them](docs/schema-change-plans.md) | `plugins/schemaplan` | Studio → Schema change plan, `novabase schema-plan` |
| Typed SDK generation | [TypeScript models and CRUD client from a NovaBase collection export](docs/typed-sdk.md) | `plugins/typedsdk` | Studio → API reference or `novabase sdk-ts` |
| OpenAPI export | [Version and check collection record contracts](docs/openapi.md) | `plugins/openapispec` | `novabase openapi export`, `novabase openapi check` |
| NovaWorkers, Stateful Rooms and Worker Rollouts | [Scoped JS, durable room state and staged code versions](docs/novaworkers.md) | `plugins/novaworkers` | Studio → Extend → NovaWorkers |
| Calls, media forwarding and call relay | [Private browser rooms, an embedded WebRTC SFU and authenticated TURN](docs/calls.md); [planned starter templates](docs/calls/templates.md) | `tools/calls` | Studio → Operate → Calls |
| NovaTunnel | [Outbound connector and dedicated self-hosted HTTPS relay](docs/novatunnel.md) | `plugins/novatunnel` | `novabase tunnel` |
| Mail Hooks | [Inbound SMTP to durable NovaFunction jobs](docs/mail-hooks.md) | `plugins/mailhooks` | Studio → Extend → Tunnel and mail |
| Streams and guards | [Redacted log streaming, API contract checks and script inventory and enforcement](docs/native-streams-and-guards.md) | `plugins/logstreams`, `plugins/contractguard`, `plugins/scriptguard` | Studio → Operate → Streams and guards |
| App request policy | [App firewall, rule simulator, service JWT gates and observed API inventory](docs/request-policy.md) | `plugins/requestpolicy` | Studio → Access → Request policy |
| Real-user speed | [Opt-in same-origin performance measurements and aggregate percentile estimates](docs/real-user-speed.md) | `plugins/realspeed` | Studio → Operate → Real-user speed |
| S3 object lifecycle | [Disabled-by-default age and prefix storage cleanup with preview](docs/s3-endpoint.md) | `plugins/s3` | Studio → Access → Storage lifecycle |
| Frontend deploys and web rules | [Immutable static releases, verified custom domains, true branded 404s, route cache, redirects, and image presets](docs/frontend-deploys.md) | `plugins/webplatform` | Studio → Build → Frontend deploys |
| File version history | [Local single-file history and restore](docs/local-file-versions.md) | `plugins/fileversions` | Opt-in and retains up to ten previous versions |
| Realtime toolkit | [Live config, connection leases, local triggers, foreground campaigns, and telemetry](docs/realtime-upgrades.md) | SQLite and native realtime | Studio → Operate, Access, Extend |
| Offline sync | [Online/offline watch and atomic revision-checked change sets](docs/offline-sync.md) | `plugins/offlinesync`, browser SDK | Configure up to 16 base collections |
| Vector buckets | Separate, owner-scoped [vector storage and search](docs/vector-buckets.md) | `plugins/vectorbuckets` | `/api/novabase/vector-buckets` |
| Teams and workspaces | [Tenant-scoped JSON documents, private files and team roles](docs/workspaces.md) | `plugins/workspaces` | Studio → Workspaces |
| Policy test matrix | [Test access rules against real CRUD routes with synthetic fixtures](docs/policy-test-matrix.md) | `plugins/policytest` | Studio → Policy tests, `novabase policy-test MATRIX` |
| Policy templates and roles | [Reviewable collection rules and managed role assignments](docs/policy-templates.md) | `plugins/policies` | `/api/novabase/policy-templates`, `_nb_roles` |
| Presence | Authenticated who-is-online with [room access rules](docs/presence.md) | `plugins/presence` | `GET /api/novabase/presence/{room}`, subscribe to `novabase/presence/{room}` |
| Full-text search | Ranked SQLite FTS5 search that respects list rules and hidden fields | `plugins/fts` | `GET /api/novabase/search/{collection}?q=term` |
| NovaFunctions | JavaScript endpoints in the embedded VM with auth levels, timeouts and hot reload | `plugins/functions` | Put `name.js` in `pb_functions/`, call `/api/novabase/fn/{name}` |
| Function egress allowlist | `// @egress host,*.suffix` header limits which hosts a function can reach with `$http.send`; `none` blocks all | `plugins/functions` | Blocked calls fail with a clear error |
| Encrypted secrets | AES-256-GCM secrets store, master key from `NB_SECRETS_KEY` (never in the database), names only in the API, exposed to a function only if it lists it in `// @secrets A,B` | `plugins/functions` | `PUT/GET/DELETE /api/novabase/secrets` |
| Queues | Durable jobs with retries, backoff, dead-letter, delay, priority and dedupe | `plugins/queues` | `_nb_queues`, `_nb_jobs`, `POST /api/novabase/queues/{name}/enqueue` |
| Durable workflows | [Checkpointed NovaFunctions, queues, timers and approvals](docs/durable-workflows.md) | `plugins/workflows` | Studio → Workflows |
| Broadcast | Pub/sub over SSE with per-channel rules, retry-safe publish, SQLite record routing, and [cursor-based reconnect recovery](docs/broadcast-recovery.md) | `plugins/broadcast` | `_nb_channels`, subscribe to `broadcast/{channel}`, `POST /api/novabase/broadcast/{channel}` |
| Vector search | Exact cosine, dot or L2 search on a vector field, optional auto-embedding | `plugins/vector` | `_nb_vector_fields`, `POST /api/novabase/vector/{collection}/search` |
| Hybrid search | Full-text (BM25) and vector rankings fused with Reciprocal Rank Fusion, weights, per-ranker rank in the response, listRule enforced | `plugins/hybrid` | `POST /api/novabase/hybrid/{collection}` |
| MCP server | Lets AI agents use your data through the Model Context Protocol, scoped by API key | `plugins/mcp` | `novabase mcp --key KEY` (stdio) or `POST /api/novabase/mcp` |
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
| Log monitors | Track logged HTTP 5xx thresholds, recovery and opt-in notification delivery | `plugins/logmonitors` | [Studio → Observability](docs/log-monitors.md) |
| Feature flags | Publish versioned Boolean flags, stable percentage rollouts and rollbacks | `plugins/featureflags` | [Studio → Feature flags](docs/feature-flags.md) |
| Local integration tests | Repeatable auth rules, realtime, flags and monitor checks against an isolated test server | `examples/local-testing` | [Run the example](examples/local-testing/README.md) |
| One-command deploy | Docker, Compose, Fly.io, Render, Koyeb and a VM installer | `Dockerfile`, `deploy/` | `deploy/install.sh` or `docker compose up` |
| Glass admin UI | Frosted glass dashboard, light and dark, phone friendly | `ui/src/css/novaglass.css` | Open `/_/` |

```mermaid
flowchart LR
    Client[Client or AI agent] -->|X-API-Key| Keys[API keys: auth + rate limit]
    Keys --> API[REST + realtime API]
    API --> Rules[Collection rules]
    Rules --> Core[Records]
    Core --> DB[(SQLite)]
    Core -->|every write| Audit[Audit log]
    Core -->|record change| Hooks[Agent hooks]
    Hooks -->|HMAC signed POST| Ext[Webhook or AI agent]
    Core --> FTS[FTS5 search index]
    API --> Presence[Presence: join / leave]
```

```mermaid
sequenceDiagram
    participant U as Client
    participant K as API keys
    participant R as Records
    participant A as Audit log
    participant H as Agent hooks
    participant W as Webhook / agent
    U->>K: POST record + X-API-Key
    K->>K: check key, count against its limit
    K->>R: allowed
    R->>A: write audit row (actor, ip, diff)
    R->>H: record event
    H->>W: signed POST, retry on failure
    R-->>U: 200 JSON
```

## NovaBase Calls

Run private voice and video rooms on your own VM, PC or server. The browser Call SDK uses the WebRTC SFU and TURN relay built into NovaBase. There is no separate media provider account or NovaBase bandwidth plan. Your host's machine, uplink and network route affect call quality and capacity.

| Status | Calls capabilities |
| --- | --- |
| **Available now** | Private rooms and browser SDK; direct media or authenticated TURN; one outgoing video slot for camera or screen sharing; DTLS-SRTP encryption between each participant and the SFU. |
| **Planned** | Business Meeting and Personal Call starters, call-invite and ringing signals, adaptive group video delivery, and optional end-to-end encryption that the host can enable. |

```mermaid
flowchart LR
    App[Browser Call SDK] -->|Authenticate and join| API[NovaBase signaling]
    API -->|Room membership and session| App
    App --> Route{Direct media reachable?}
    Route -->|Yes| SFU[Built-in WebRTC SFU]
    Route -->|No| TURN[Built-in TURN relay]
    TURN --> SFU
    SFU -->|Forward media| Peers[Other room participants]
```

Read the [self-hosting and setup guide](docs/calls.md) for HTTPS, media ports, bandwidth and browser notifications. See the [Call SDK template guide](docs/calls/templates.md) for every pictured control and which parts are planned.

### Business Meeting template

The planned room-first starter: the meeting stage and bottom controls, then the share preview with chat. Sharing replaces the presenter's camera in both templates.

![Business Meeting template design: default room with centered participant tile and grouped bottom controls.](docs/calls/images/business-meeting.jpg)

![Business Meeting template design: screen sharing with a preview stage, self tile and right-side chat.](docs/calls/images/business-screen-share.jpg)

### Personal Call template

The planned contact-first starter: one-to-one voice and video, plus the group voice grid. Both layouts are NovaBase template designs and are not yet available in the SDK.

![Personal Call template design: one-to-one voice with a centered avatar and video with self-view in the corner.](docs/calls/images/personal-one-to-one.jpg)

![Personal Call template design: group voice grid with active-speaker highlight and a bottom call toolbar.](docs/calls/images/personal-group-voice.jpg)

## Deploy

| Target | File | Notes |
| --- | --- | --- |
| Android (Termux) | `deploy/agt/install.sh` | Builds on the device, runs as a Termux service |
| Any Linux VM | `deploy/install.sh` | Builds, installs a service, creates the superuser |
| Docker | `Dockerfile`, `deploy/docker-compose.yml` | Mount a volume on `/pb_data` |
| Fly.io | `deploy/fly.toml` | Free allowance, add a volume |
| Render, Koyeb | `render.yaml`, `deploy/koyeb.md` | Free tiers have no persistent disk, use for demos |

[Android DNS and auth email](docs/android-dns-and-mail.md): automatic DNS on AGT, manual settings, and migration from a DNS helper.

## Architecture

```mermaid
flowchart LR
    Client[Web / mobile / CLI client] -->|REST + SSE realtime| API[apis/ router]
    Admin[Admin UI ui/] -->|REST| API
    API --> Core[core/ app, collections, records]
    Core --> DB[(SQLite)]
    Core --> Files[(File storage: local or S3)]
    Hooks[Go hooks and JS VM plugin] --> Core
```

## How it works

A request goes through one router, the rule engine, then SQLite. Writes fan out to realtime subscribers.

```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant R as Router (apis/)
    participant A as Auth + API rules
    participant K as Core (collections, records)
    participant D as SQLite
    participant S as Realtime (SSE)
    C->>R: POST /api/collections/posts/records
    R->>A: Resolve token, check collection rule
    A-->>R: Allowed
    R->>K: Validate fields, run hooks
    K->>D: INSERT in a transaction
    D-->>K: Saved record
    K-->>C: 200 JSON
    K->>S: Publish create event
    S-->>C: Push to subscribed clients
```

## Request lifecycle at a glance

| Stage | What happens | Code |
| --- | --- | --- |
| Route | Match path, apply middlewares (CORS, rate limit, panic recover) | `apis/` |
| Authenticate | Read the token, load the auth record | `apis/middlewares.go` |
| Authorize | Evaluate the collection API rule | `core/` |
| Execute | Validate, run Go and JS hooks, write to SQLite | `core/`, `plugins/jsvm/` |
| Respond | JSON response, then realtime event | `apis/`, `core/` |

## Build and release flow

```mermaid
flowchart LR
    Src[Go + admin UI source] --> Build[go build ./examples/base]
    Build --> Bin[(single novabase binary)]
    Bin --> Run[./novabase serve]
    Run --> Data[(pb_data: SQLite + files)]
    Run --> UI[/_/ admin dashboard/]
```

## Run it

Needs Go 1.27.5+.

```sh
go build -o novabase ./examples/base
./novabase serve
```

The admin UI is served at `http://127.0.0.1:8090/_/`. Data lives in `pb_data/` next to the binary.

## Use it as a Go library

```go
package main

import (
    "log"

    "github.com/segz7448/novabase"
    "github.com/segz7448/novabase/core"
)

func main() {
    app := novabase.New()

    app.OnServe().BindFunc(func(se *core.ServeEvent) error {
        se.Router.GET("/hello", func(re *core.RequestEvent) error {
            return re.String(200, "Hello world!")
        })
        return se.Next()
    })

    if err := app.Start(); err != nil {
        log.Fatal(err)
    }
}
```

## Compatibility notes

| Item | Status |
| --- | --- |
| Go module path | `github.com/segz7448/novabase` |
| Binary name | `novabase` |
| Data directory (`pb_data`), `pb_` names | Unchanged, same as upstream |
| JS and Dart SDKs | The upstream clients work against the NOVABASE API. The dashboard uses the JavaScript client under a local `novabase` dependency alias. |
| Version | Pre-1.0, no backward compatibility guarantee |

## Turbo Engine X100

Response cache (write-invalidated, per-identity keys, miss coalescing), batched log inserts, cached SQL rewriting, pool and GC tuning, opt-in AI answer cache (`cache_ttl`, temperature 0 only). Numbers: see `docs/turbo-benchmark.md` (reads) and `docs/turbo-write-benchmark.md` (writes). Write path: search index updates by rowid instead of a full scan, WAL checkpoints run in the background (`NB_WAL_BG=0` turns that off). Env: `NB_CACHE_TTL`, `NB_GOGC`, `NB_MEMLIMIT_MB`.

## OS sandbox for agent commands

`POST /api/novabase/sandbox/run` and the MCP tool `run_command` run a command under bubblewrap: no network (opt in with `network:true`), read-only system, empty `/home` and `/etc`, private `/tmp`, wall-clock, memory and CPU limits, output cap. Needs a superuser or an API key with the `sandbox` scope. Every run is written to the audit log. Linux only; needs `bwrap` and `prlimit`.
