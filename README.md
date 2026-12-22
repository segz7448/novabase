![Silent looping tour of the NovaBase control plane](docs/screenshots/tour.gif)

<p align="center">
  <img src="assets/novabase-banner.jpg" alt="NovaBase: a backend in one executable" width="420">
</p>

# NovaBase

NovaBase is a self-hosted backend in one executable. It includes SQLite, authentication, file storage, realtime updates and a web control plane. Turn on features like messaging, private WebRTC calls, JavaScript workers and static web hosting as your app needs them.

[Quick start](#quick-start) · [Hosting](#what-you-need-to-host-it) · [Control plane tour](#control-plane-tour) · [Feature reference](docs/feature-reference.md)

## Quick start

Download and verify the archive for your machine from the [official NovaBase releases](https://github.com/segz7448/novabase/releases). Use a verified release containing the security fixes described in the [Linux install guide](docs/linux-install.md), or build a reviewed exact source revision with the toolchain pinned in `go.mod`. The UI is embedded; Node is only needed when rebuilding the UI source.

```sh
./novabase superuser create you@example.com
./novabase serve --http=127.0.0.1:8090
```

On Windows use `novabase.exe`. Create the first superuser in the local terminal; the command prompts for the password without echoing. NovaBase does not print a setup token. Then sign in to Studio at `http://127.0.0.1:8090/_/`. Try creating a `tasks` collection with a `title` and `done` field. Add a test task in **Studio → Table editor**, then open **API reference** for a request example. Set collection rules and test as a normal app user before connecting a client. Never ship a superuser token to your app.

```mermaid
flowchart LR
    A[Web or mobile app] --> B[NovaBase API and access rules]
    B --> C[(SQLite records)]
    B --> D[Local or S3-compatible files]
    C --> E[Realtime events and background jobs]
```

## What you need to host it

Run one NovaBase process on an always-on host with writable persistent storage. Use DNS and HTTPS for public traffic, restrict Studio access and keep backups off the host. The default data directory is `pb_data`; containers must mount `/pb_data`. Let the proxy pass SSE responses without buffering. Use `/api/health` for liveness, then separately test mail, storage, messaging and calls if you enable them.

| Host | Start here |
| --- | --- |
| Linux VM, PC or laptop | [Verified Linux install guide](docs/linux-install.md). Run as a non-root user, keep the origin on loopback, and put public traffic behind HTTPS. |
| Containers | [Docker Compose and volume upgrades](docs/docker.md), [Fly.io](deploy/fly.toml), [Render](render.yaml) or [Koyeb](deploy/koyeb.md). An ephemeral disk is for demos only. |
| AGT (Windows, Linux and Android) | [AGT setup](deploy/agt/README.md) · [AGT for Android](https://github.com/kilomene/Agt). Build the AGT Android bundle or choose a binary that matches your desktop host. |

**AGT** is a standalone hosting platform that provides a Linux VM-style environment. It has Windows, Linux and Android versions, and the Android version is built on the Linux version. Authorized agents can run operations on it, such as deploying and restarting workloads and checking logs.

| Feature | What you supply or enable |
| --- | --- |
| SQLite, auth, policy rules and APIs | A persistent disk, HTTPS, collection rules and backups. No separate database service. Add provider credentials and callback URLs only for sign-in methods that need them. |
| Static sites and DNS | Build and ZIP your static files. Set a dedicated public site origin, publish the requested ownership and routing records, and set up HTTPS. [Frontend hosting](docs/frontend-deploys.md) · [DNS screenshot](docs/screenshots/dns.webp) |
| SMTP and inbound email | For verification and reset mail, set the sender, SMTP server, TLS and any credentials. To receive mail, Mail Hooks separately needs a reachable SMTP listener, MX, exact recipient routes and appropriate TLS. [Outbound mail and DNS](docs/android-dns-and-mail.md) · [Mail Hooks](docs/mail-hooks.md) |
| S3, R2 and backups | For external uploads or backup storage, configure the bucket endpoint and restricted credentials. NovaBase's own S3-compatible endpoint is a separate choice. Schedule off-host backups and prove a restore. [S3](docs/s3-endpoint.md) · [Backup verification](docs/sqlite-recovery.md) |
| Realtime and offline sync | Use normal app auth and SSE-friendly HTTPS ingress. Enable offline sync per collection and handle reconnects and write conflicts. [Realtime kit](docs/realtime-upgrades.md) · [Offline sync](docs/offline-sync.md) |
| WebRTC calls | Enable Calls, serve signaling over HTTPS, and make media and TURN reachable from clients. Defaults: SFU UDP `50000`, TURN UDP/TCP `3478`, optional TURN TLS/TCP `5349`. An HTTP proxy alone cannot carry the media. [Call SDK, signaling and ports](docs/calls.md) |
| Messaging | Register apps in Projects. Web Push needs HTTPS, a service worker and opt-in; mobile push needs the selected FCM, APNs or UnifiedPush setup. App inbox is separate. [Projects and Messaging](docs/messaging-console.md) · [Native transports](docs/native-notification-transports.md) |
| Workers, functions and workflows | Enable worker execution with `NOVABASE_WORKERS=1`, configure routes and scoped bindings, and run only trusted code. NovaFunctions and workflows handle server jobs and retries separately. [NovaWorkers](docs/novaworkers.md) · [Workflows](docs/durable-workflows.md) |
| NovaTunnel | Run the HTTPS relay on a reachable host with your DNS/TLS, and run a connector beside your loopback app. It forwards HTTP and WebSockets, not UDP or arbitrary TCP. [NovaTunnel setup](docs/novatunnel.md) |

## Control plane tour

The menu is **Dashboard → Collections → Studio → Logs → Settings**. Dashboard opens after sign-in. Collections is the direct schema and record workbench; Studio groups focused tools for the same instance. The screenshot links open real stills from a disposable test instance.

### Dashboard, Collections and Logs

| Screen | What it does | Example | Screenshot |
| --- | --- | --- | --- |
| Dashboard | Shows request volume, errors, latency and database size. | Check whether errors increased after a test release. | [Still](docs/screenshots/dashboard.webp) |
| API keys | Issue and revoke scoped client keys and configure per-client rate limits. | Give one server integration a narrow key without sharing the superuser credential. | [Still](docs/screenshots/dashboard-api-keys.webp) |
| Agent hooks | Manage signed record-event hooks and review delivery attempts. | Notify an order service when an order is created. | [Still](docs/screenshots/dashboard-agent-hooks.webp) |
| Audit log | Inspect recorded changes and their actor, action and timestamps. | Trace who changed a test order and when. | [Still](docs/screenshots/dashboard-audit-log.webp) |
| Queues | See queue status and recorded background job outcomes. | Check whether a receipt job is waiting, running or failed. | [Still](docs/screenshots/dashboard-queues.webp) |
| Collections | Create collections and fields, inspect raw records and edit per-action API rules. | Create an `orders` collection with a relation to `customers`. | [Still](docs/screenshots/admin-collections.webp) |
| Logs | Search and filter request logs for traffic and errors. | Find an HTTP 500 around the time a test request failed. | [Still](docs/screenshots/admin-logs.webp) |

### Studio 01 · Build

| Screen | What it does | Example | Screenshot |
| --- | --- | --- | --- |
| Table editor | Browse and edit rows in a spreadsheet-style view. | Open `tasks`, add “Book venue” and mark it done. | [Still](docs/screenshots/studio-table.webp) |
| SQL editor | Runs SQL as a superuser. Keep it off the app’s client side. | Run `SELECT COUNT(*) FROM tasks;` on test data. | [Still](docs/screenshots/studio-sql.webp) |
| Schema visualizer | See your collections and their relation fields in one diagram. | Follow the relation from `orders` to `customers` to see how they connect. | [Still](docs/screenshots/studio-schema.webp) |
| [Schema change plan](docs/schema-change-plans.md) | Review the difference between a desired schema and the running schema without applying it. | Preview a proposed `dueDate` field before shipping a migration. | [Still](docs/screenshots/studio-schema-plan.webp) |
| [Frontend deploys](docs/frontend-deploys.md) | Stages and activates static builds, and controls domains, redirects and cache. | Publish a storefront ZIP, then roll back to the previous release if needed. | [Still](docs/screenshots/studio-frontend-deploys.webp) |
| [Import](docs/data-import.md) | Map CSV or JSON columns to fields, dry-run the import and check rollback options. | Preview a CSV of customer names and emails before importing it into `customers`. | [Still](docs/screenshots/studio-import.webp) |
| [Auto-expiry](docs/record-ttl.md) | Set a time-to-live rule that deletes eligible records after a date field passes. | Remove expired invitation rows based on their `expiresAt` date. | [Still](docs/screenshots/studio-auto-expiry.webp) |
| [History](docs/record-history.md) | Review saved versions of a record, restore an earlier version or manage draft/publish on supported collections. | Restore yesterday's product description or review a draft before publishing it. | [Still](docs/screenshots/studio-history.webp) |
| [API reference](docs/typed-sdk.md) | Browse callable collection APIs and preview request formats; inspect aggregate queries and export typed client code. | Open `tasks` to copy a list request, then export TypeScript models for your frontend. | [Still](docs/screenshots/studio-api.webp) |

### Studio 02 · Access

| Screen | What it does | Example | Screenshot |
| --- | --- | --- | --- |
| Authentication | Manage records in app auth collections, such as user accounts and verification status. | Find the test account in `users` and check whether its email is verified. | [Still](docs/screenshots/studio-auth.webp) |
| [Auth settings](docs/passkeys.md) | Configures methods, providers, MFA, OTP and token options. | Enable passkeys after setting the right HTTPS origin. | [Still](docs/screenshots/studio-auth-settings.webp) |
| [RLS Policies](docs/policy-templates.md) | Sets per-action record API rules over SQLite; this is not PostgreSQL RLS. | Let a signed-in user read only their own tasks. | [Still](docs/screenshots/studio-policies.webp) |
| [Policy tests](docs/policy-test-matrix.md) | Run saved CRUD access checks using synthetic accounts and records. | Confirm Alice can edit her task and Bob cannot before changing a rule. | [Still](docs/screenshots/studio-policy-tests.webp) |
| [Workspaces](docs/workspaces.md) | Manage tenant-scoped teams, roles, documents and private files. | Give a project's editor write access without making them an instance admin. | [Still](docs/screenshots/studio-workspaces.webp) |
| [App inbox](docs/app-inbox.md) | Publish private, persistent messages with unread state and realtime refresh. | Add an order receipt to one customer's inbox so they can read it the next time they open the app. | [Still](docs/screenshots/studio-app-inbox.webp) |
| [Foreground campaigns](docs/realtime-upgrades.md) | Show eligible signed-in users a targeted card or banner while the app is visible. | After a first successful upload, show a one-time tip. This does not send a push notification. | [Still](docs/screenshots/studio-foreground-campaigns.webp) |
| [Projects](docs/messaging-console.md) | Register Web/PWA, Android and iOS apps by project, download client configs and open the project's separate Messaging tools. | Create an Orders project, copy the Web config and prepare an order update for one test installation. | [Still](docs/screenshots/studio-web-push.webp) |
| Storage | Set where normal record files are stored: local disk or an external S3-compatible bucket such as R2. | Keep files local for development and configure a scoped R2 bucket for hosted product images. | [Still](docs/screenshots/studio-storage.webp) |
| [S3 endpoint](docs/s3-endpoint.md) | Give your app a NovaBase-hosted S3-compatible API for buckets and objects. | Point an S3 client at your own instance and give it access to one bucket, not instance admin access. | [Still](docs/screenshots/studio-s3-storage.webp) |
| [Storage lifecycle](docs/s3-endpoint.md) | Preview then enable rules for eligible objects and abandoned multipart uploads in the built-in S3 endpoint. | Check which objects under `tmp/` would expire before enabling a cleanup rule. | [Still](docs/screenshots/studio-storage-lifecycle.webp) |
| [Field encryption](docs/field-encryption.md) | Encrypt selected fields at rest and manage the server-side encryption configuration. | Protect a stored reference code, and keep the encryption key in your host's secret store. | [Still](docs/screenshots/studio-field-encryption.webp) |
| [Sessions](docs/sessions.md) | See and revoke supported sign-in sessions. | Sign a lost phone out without asking the user to delete their account. | [Still](docs/screenshots/studio-sessions.webp) |
| [Anonymous auth](docs/anonymous-auth.md) | Let a user start as a guest, then upgrade to a verified account. | Let a shopper build a cart first, then verify their email at checkout. | [Still](docs/screenshots/studio-anonymous-auth.webp) |
| [IP firewall](docs/ip-firewall.md) | Allow or block networks for the API and Studio. It starts off. | Allow the admin VPN and health-check network before enabling a deny rule. | [Still](docs/screenshots/studio-ip-firewall.webp) |
| [Request policy](docs/request-policy.md) | Review observed routes, simulate app request rules and manage service token gates. | Simulate a policy requiring an expected service token for a private job route before enforcing it. | [Still](docs/screenshots/studio-request-policy.webp) |

### Studio 03 · Operate

| Screen | What it does | Example | Screenshot |
| --- | --- | --- | --- |
| [Observability](docs/log-monitors.md) | Track request, error and latency trends, and set alert thresholds with Log monitors. | Watch for a rise in HTTP 5xx or reopened crash groups after a release. | [Still](docs/screenshots/studio-observability.webp) |
| [Live telemetry](docs/realtime-upgrades.md) | Watch short-lived test sessions and recent aggregate client activity without recording event payloads. | Send `checkout.review.opened` from your test device and confirm its event name arrives. | [Still](docs/screenshots/studio-live-telemetry.webp) |
| [Streams and guards](docs/native-streams-and-guards.md) | Set up redacted log streams, API contract checks and script inventory/enforcement. | Review a changed response against its saved API contract before you deploy it. | [Still](docs/screenshots/studio-native-guards.webp) |
| [Crash reports](docs/crash-reports.md) | Group client-reported errors and inspect stack traces by release. | See whether repeated checkout errors started in version `1.4.0`. | [Still](docs/screenshots/studio-crash-reports.webp) |
| [Analytics](docs/analytics.md) | Inspect product events, conversion funnels and retention. | Compare how many visitors went from viewing an item to adding it to the cart. | [Still](docs/screenshots/studio-analytics.webp) |
| [Real-user speed](docs/real-user-speed.md) | Shows opt-in browser load, responsiveness and layout-shift metrics. | Check the median load time after you replace a large image. | [Still](docs/screenshots/studio-real-speed.webp) |
| [Request traces](docs/request-traces.md) | Follow sampled requests through HTTP, functions and supported background deliveries. | Check whether a slow order update spent time in the function or its delivery path. | [Still](docs/screenshots/studio-request-traces.webp) |
| [SQLite advisor](docs/sqlite-advisor.md) | Review observed read latency and candidate indexes; it does not auto-create an index. | Check a frequently used `orders` status filter before adding an index in a migration. | [Still](docs/screenshots/studio-sqlite-advisor.webp) |
| [Feature flags](docs/feature-flags.md) | Roll out a boolean feature to a stable percentage and roll it back if needed. | Enable the new checkout button for 5% of the audience before widening the rollout. | [Still](docs/screenshots/studio-feature-flags.webp) |
| [Remote config](docs/remote-config.md) | Version JSON settings, stage activation and run sticky A/B experiments. | Prepare a new free-shipping message and activate it when the app is ready. | [Still](docs/screenshots/studio-remote-config.webp) |
| [Live queries](docs/live-queries.md) | Watch a filtered, sorted and limited record list and keep its first page current. | Keep the ten newest open tasks visible and refill the list when one is completed. | [Still](docs/screenshots/studio-live-queries.webp) |
| [Geo search](docs/geo.md) | Find permitted records near a point using a geoPoint field. | Show pickup locations within a few kilometers of a customer. | [Still](docs/screenshots/studio-geo-search.webp) |
| Logs | Inspect request and audit activity without leaving Studio. | Check which request followed a failed sign-in attempt. | [Still](docs/screenshots/studio-logs.webp) |
| [Realtime](docs/realtime-upgrades.md) | Inspect live record events as they arrive. | Open the viewer, edit a task in another session and observe the update. | [Still](docs/screenshots/studio-realtime.webp) |
| [Calls](docs/calls.md) | Manages private WebRTC rooms, members and built-in SFU/TURN status. Media is not end-to-end encrypted. | Give two users access to a support room and join through your app’s browser SDK. | [Still](docs/screenshots/studio-call-rooms.webp) |
| [Backups](docs/point-in-time-recovery.md) | Create and restore snapshots, schedule backups and inspect recovery options. | Take a backup before an upgrade, then verify it and test restoring to a separate instance. | [Still](docs/screenshots/studio-backups.webp) |

### Studio 04 · Extend

| Screen | What it does | Example | Screenshot |
| --- | --- | --- | --- |
| Platform | Find feature status and controls for API keys, hooks, AI guardrails and other platform integrations. | Check whether an integration is configured before wiring it into your app. | [Still](docs/screenshots/studio-platform.webp) |
| Edge functions | Work with NovaFunctions, trusted server-side JavaScript hooks and their egress rules. | Add a `format_receipt` function that formats a receipt for an authorized app user. | [Still](docs/screenshots/studio-functions.webp) |
| [NovaWorkers](docs/novaworkers.md) | Set up scoped JavaScript, persistent room state and staged releases without a worker provider. | Try a new checkout worker release on 5% of traffic and roll back if it misbehaves. | [Still](docs/screenshots/studio-nova-workers.webp) |
| [Tunnel and mail](docs/novatunnel.md) | Find setup and status information for NovaTunnel and inbound Mail Hooks. Tunnel relay and connector run separately. | Publish your local catalog through your dedicated tunnel relay, or route inbound support mail to a ticket function. | [Still](docs/screenshots/studio-transports.webp) |
| [Workflows](docs/durable-workflows.md) | Define durable steps, timers and human approval gates. | Wait for approval before a multi-step fulfillment workflow continues. | [Still](docs/screenshots/studio-workflows.webp) |
| [Local triggers](docs/realtime-upgrades.md) | Queue a local NovaFunction or workflow when a selected record changes. | On the first transition of an order to `paid`, queue an idempotent fulfillment job. | [Still](docs/screenshots/studio-local-triggers.webp) |
| [Prompt tests](docs/prompt-regressions.md) | Compare pinned prompt versions with saved render or replay cases. | Check that a receipt summarizer still returns the expected JSON fields before switching versions. | [Still](docs/screenshots/studio-prompt-tests.webp) |
| NovaBase | Explore the NovaBase-specific toolkit and shortcuts to its APIs and features. | Locate the queues or search tools when adding a background job or a search box. | [Still](docs/screenshots/studio-novabase.webp) |

### Inside Projects and Messaging

| Screen | What it does | Example | Screenshot |
| --- | --- | --- | --- |
| Project overview | Registers web, Android and iOS apps. | Add an Orders web app. | [Still](docs/screenshots/projects-apps.webp) |
| General settings | Shows apps and lets you re-download public config. | Copy the Web config into a local app. | [Still](docs/screenshots/projects-general-settings.webp) |
| Messaging settings | Configures VAPID and optional native transports. | Use a separate APNs development slot for testing. | [Still](docs/screenshots/projects-provider-settings.webp) |
| Service accounts | Issues and revokes project-scoped backend send keys. | Give your order server a send-only key, not an admin token. | [Still](docs/screenshots/projects-service-accounts.webp) |
| Compose | Prepares content, audience and schedule for review. | Preview an “Order ready” notice for one test user. | [Still](docs/screenshots/projects-compose.webp) |
| Campaigns and installations | Tracks scheduled sends, outcomes and installations. | Check whether a test send was queued, accepted or acknowledged. | [Still](docs/screenshots/projects-campaigns.webp) |

### Settings

| Screen | What it does | Example | Screenshot |
| --- | --- | --- | --- |
| Application | Configure instance-wide application details including name and App URL. | Set the public base URL so verification links point to the right HTTPS host. | [Still](docs/screenshots/admin-settings.webp) |
| Mail settings | Configure outbound SMTP and sender details for NovaBase mail. | Send a verification message to an account you control and check that it arrives. | [Still](docs/screenshots/admin-settings-mail.webp) |
| Files storage | Configure the record file backend, including an S3-compatible endpoint. | Use an R2 bucket to keep user uploads separate from the VM's disk. | [Still](docs/screenshots/admin-settings-storage.webp) |
| Backups | Create, schedule and restore backups, and configure a separate backup destination. | Keep a pre-upgrade backup and restore it into a disposable instance. | [Still](docs/screenshots/admin-settings-backups.webp) |
| Crons | Inspect registered cron jobs, schedules and available run controls. | Review when the next scheduled maintenance job runs. | [Still](docs/screenshots/admin-settings-crons.webp) |
| Export collections | Copy collection definitions for versioning or transfer. | Commit a schema export along with a migration review. | [Still](docs/screenshots/admin-settings-export-collections.webp) |
| Import collections | Apply collection definitions from a verified schema export. | Recreate a known set of tables in a fresh test instance. | [Still](docs/screenshots/admin-settings-import-collections.webp) |
| SQL console | Inspect the database with the classic administrative SQL tool. | Run a read-only count against a test collection. | [Still](docs/screenshots/admin-settings-sql.webp) |

## SDKs and reference

- [Feature inventory](docs/feature-reference.md): APIs and features that do not have their own screen, including full-text/vector search, queues, AI tooling and MCP.
- [JavaScript](clients/javascript), [Dart](clients/dart), [Python](clients/python/README.md), [TypeScript generator](docs/typed-sdk.md) and [OpenAPI export](docs/openapi.md). To embed NovaBase in Go, start with the [standalone application](examples/base/main.go).
- [Release notes](RELEASE-NOTES.md), [local integration examples](examples/local-testing/README.md) and [contributing](CONTRIBUTING.md).

## License and attribution

[![Nova Inc. logo](assets/nova-inc-logo.svg)](https://license.novamail.store)

NovaBase's original code uses [NASL 1.0](LICENSE). See the [inherited license](LICENSE.md), [NOTICE](NOTICE) and [third-party notices](THIRD-PARTY-NOTICES.txt) for their respective terms.

### Quiet hosting on Android phones

Use the opt-in [quiet hosting profile](docs/quiet-profile.md) for unattended phone hosts. The guide lists the exact flags, maintenance timing, staging and rollback.
