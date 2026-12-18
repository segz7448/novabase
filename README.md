![Silent looping tour through the NovaBase Dashboard, Collections, all 49 Studio pages, Projects and Messaging, Logs and Settings](docs/screenshots/tour.gif)

<p align="center">
  <img src="assets/novabase-banner.jpg" alt="NovaBase: a backend in one executable" width="100%">
</p>

# NovaBase

**A backend you run on your own machine, in one executable.** NovaBase brings together a SQLite database, user accounts, file storage, realtime updates and a web control plane. The distribution also includes features for notifications, scheduled jobs, static sites, JavaScript workers and private WebRTC calls. Start with the database and auth; turn on the parts your app needs.

[Run locally](#run-locally) · [What you need to host it](#what-you-need-to-host-it) · [Tour every screen](#control-plane-tour) · [Realtime kit](#realtime-kit) · [WebRTC calls](#webrtc-calls) · [Feature reference](docs/feature-reference.md) · [License](#license-and-attribution)

![NovaBase after sign-in: Operations overview and the Dashboard, Collections, Studio, Logs and Settings navigation](docs/screenshots/dashboard.webp)

## Run locally

1. Download the archive for your OS and CPU from the [NovaBase v0.1.2 release](https://github.com/segz7448/novabase/releases/tag/novabase-v0.1.2). Verify it against the release's `checksums.txt`, then extract it. For the current branch and the exact UI shown here, build from source instead. The screenshots show the branch after v0.1.2.
2. Start the included executable and open **`http://127.0.0.1:8090/_/`**. On a fresh local install, follow the setup link printed in the terminal to create your first superuser. Use a unique password. That account administers your instance; it is separate from your app's user accounts.
3. In **Collections**, create a base collection called `tasks` with a `title` text field and a `done` boolean. In **Studio → Build → Table editor**, add a test row. In **API reference**, open `tasks` for request examples. Before connecting an app, configure its collection rules and test them as an ordinary app user. Never ship a superuser token to a client.

```sh
./novabase serve --http=127.0.0.1:8090
```

From source (Go **1.27.5** or newer, per `go.mod`):

```sh
git clone --branch novabase --single-branch https://github.com/segz7448/novabase.git
cd novabase
go build -o novabase ./examples/base
./novabase serve --http=127.0.0.1:8090
```

The admin UI is embedded. Install Node and rebuild `ui/` only if you are changing its source. On Windows use `novabase.exe`. The HTTP liveness endpoint is `/api/health`. By default the instance uses a `pb_data/` folder next to the executable; use `--dir` to choose a persistent path.

## What you need to host it

A typical production setup is **one always-on VM**, a persistent data directory, a DNS name pointing to the host and HTTPS. Put a TLS reverse proxy in front of the app and bind NovaBase to loopback when the proxy runs on the same machine. Pass streaming responses through without buffering for realtime connections. Restrict admin access and back up before upgrading. SQLite is embedded; do not point multiple independent NovaBase processes at one shared database volume.

```mermaid
flowchart LR
    U[Web or mobile app] -->|HTTPS| P[TLS proxy or ingress]
    P --> N[NovaBase process]
    N -->|CRUD, auth and rules| D[(Persistent SQLite)]
    N -->|SSE updates| P
    N --> F[Local files or configured object storage]
    N --> Q[Local jobs and workflows]
    D --> B[Backups and restore tests]
```

| If you want… | What comes with NovaBase | What you supply or enable |
| --- | --- | --- |
| Database, auth, API, Studio, realtime | SQLite, REST-style CRUD, collection rules, admin UI, SSE, jobs | A supported host or container, persistent writable disk, HTTPS for internet use, and regular backups. No PostgreSQL or Redis service is needed for this setup. |
| Static web hosting on your domain | Versioned static releases, route cache, redirects, image presets and domain verification | A separate public site host/origin from admin, your DNS records and an HTTPS setup. See [Frontend hosting](#frontend-hosting-and-custom-domains). |
| Sign-in, verification and reset email | Auth flow and background SMTP submission | Configure the SMTP server, sender and TLS, plus server credentials if required. See [SMTP and email](#smtp-and-email). |
| Receive email as app events | Optional SMTP intake, spool and NovaFunction delivery | Reachable MX host and port, domain/MX records, routes and TLS. Provider and network restrictions still apply. |
| S3 or Cloudflare R2 for files/backups | S3-compatible client with local storage as an alternative | A bucket with a scoped credential, endpoint and region as needed. These are separate settings for files and backups. |
| An S3-compatible endpoint for your apps | NovaBase's own bucket/object API | Enable and configure the endpoint, give the app restricted access keys, and plan capacity and backups. This does not require an R2 account. |
| Messaging and notifications | Projects, Web Push, app inbox, campaigns, durable attempts and app receipts | HTTPS and a service worker for Web Push; native registration and provider credentials for FCM/APNs, or a supported UnifiedPush distributor. Native transports are optional. |
| WebRTC voice/video | Browser Call SDK, media SFU and authenticated TURN | Enable Calls, use HTTPS signaling, expose the specified media and relay ports, and supply a reachable IPv4 address and enough uplink. HTTP hosting alone is not enough. |
| NovaWorkers | Scoped JS runtimes, room state and release rollouts | Enable execution with `NOVABASE_WORKERS=1`, then set up routes, bindings and access per worker. Run only trusted code. |
| NovaTunnel | Relay and outbound connector commands in the same binary | A reachable HTTPS relay with DNS/TLS on a separate public origin; a phone/PC running the local app and a connector. It is not a hosted tunnel service or a UDP relay. |
| Passkeys and external services | Opt-in passkeys, OAuth connections, AI proxy and other integrations | Set the public URL and allowed origins; add provider credentials only for the integrations you turn on. Keep server credentials out of configs handed to clients. |

| Host | Starting point | Before you rely on it |
| --- | --- | --- |
| Linux VM | [VM installer](deploy/install.sh) | Protect the admin UI, provision HTTPS and test a backup restore. |
| PC / laptop | [Release binaries](https://github.com/segz7448/novabase/releases/tag/novabase-v0.1.2) or source build | Keep it awake and connected; local development does not require public access. |
| Docker or Compose | [Dockerfile](Dockerfile) and [Compose file](deploy/docker-compose.yml) | Mount `/pb_data` on a persistent volume. The sample Compose publishes HTTP `8090`; bind to loopback or restrict ingress if your TLS proxy fronts it. |
| AGT (Windows, Linux and Android) | [AGT hosting notes](deploy/agt/host-with-agt.md) · [AGT for Android](https://github.com/kilomene/Agt) | Choose the NovaBase build that matches the operating system and CPU of the runtime that will run it. Keep the deployment data on persistent disk. |
| Container host | [Fly.io config](deploy/fly.toml), [Render blueprint](render.yaml), [Koyeb guide](deploy/koyeb.md) | Check plan limits, persistent volumes and networking. An ephemeral filesystem is fine for a demo, not for data you need to keep. |

**AGT** is a standalone hosting platform that provides a Linux VM-style environment. It has Windows, Linux and Android versions, and the Android version is built on the Linux version. Authorized agents can run operations on it, such as deploying and restarting workloads and checking logs. The [Android project](https://github.com/kilomene/Agt) documents how its native app runs and supervises workloads in its own Linux environment.

## Control plane tour

The menu follows **Dashboard → Collections → Studio → Logs → Settings**. Dashboard is the default after sign-in. **Collections** is the direct database workbench; **Studio** gives you task-specific tools for the same instance. **Logs** is for request troubleshooting and **Settings** is for server configuration.

The screenshots below are from local NovaBase sessions with disposable test data. Each clip is a silent loop recorded in the browser. Use **View full-size screenshot** for a still frame. The four Studio groups follow the actual sidebar order.

[Dashboard](#dashboard) · [Collections](#collections) · [Studio](#studio) · [Logs](#logs) · [Settings](#settings)
### Dashboard

Operations overview is the first screen after signing in. Use it to see request volume, errors, latency, stored rows and database size, and jump to commonly used Studio tools.

**Example:** After a test release, open Dashboard, look for a rise in failed requests, then follow up in Logs or Request traces.

![NovaBase control plane: Operations overview](docs/screenshots/dashboard.gif)

[View full-size screenshot](docs/screenshots/dashboard.webp)

#### API keys

Issue and revoke scoped client keys and configure per-client rate limits. A key is a server secret. Use a scope and limit that fit the integration, and verify what it can do before using it with production data.

**Example:** Give one server integration a narrow key without sharing the superuser credential.

![NovaBase control plane: API keys](docs/screenshots/dashboard-api-keys.gif)

[View full-size screenshot](docs/screenshots/dashboard-api-keys.webp)

#### Agent hooks

Manage signed record-event hooks and review delivery attempts. Set the pattern for the events you want and verify signatures at the receiver. Keep its processing retry-safe; a repeated event can be legitimate.

**Example:** Notify an order service when an order is created.

![NovaBase control plane: Agent hooks](docs/screenshots/dashboard-agent-hooks.gif)

[View full-size screenshot](docs/screenshots/dashboard-agent-hooks.webp)

#### Audit log

Inspect recorded changes and their actor, action and timestamps. Audit and HTTP logs answer different questions. A record change can show up here even when the user's visible screen did not change.

**Example:** Trace who changed a test order and when.

![NovaBase control plane: Audit log](docs/screenshots/dashboard-audit-log.gif)

[View full-size screenshot](docs/screenshots/dashboard-audit-log.webp)

#### Queues

See queue status and recorded background job outcomes. Check the job history and target before retrying; make the effect safe if the job may have run once already.

**Example:** Check whether a receipt job is waiting, running or failed.

![NovaBase control plane: Queues](docs/screenshots/dashboard-queues.gif)

[View full-size screenshot](docs/screenshots/dashboard-queues.webp)

### Collections

Create collections and fields, inspect raw records and edit per-action API rules. This is the direct schema and record workbench, while Studio's Table editor, API reference and policy pages present focused views of the same app.

**Example:** Create an `orders` collection with a relation to `customers`.

![NovaBase control plane: Collections](docs/screenshots/admin-collections.gif)

[View full-size screenshot](docs/screenshots/admin-collections.webp)

### Studio

Open Studio to work on the same instance through focused tools. It starts in Table editor. Use the sidebar to switch tools, or use **Find a page** to go directly to a screen.

[Build](#01-build) · [Access](#02-access) · [Operate](#03-operate) · [Extend](#04-extend)

**Example:** Open Studio to add a test task, then use Access to confirm its record rules and Operate to watch an update.

![NovaBase control plane: Studio opens in Table editor](docs/screenshots/studio-table.gif)

[View full-size screenshot](docs/screenshots/studio-table.webp)

### 01 Build

#### Table editor

Browse and edit rows in a spreadsheet-style view. Pick a collection first. Use the table for row edits; go to Collections to add fields or change the API rules. Test access in the app, since a superuser sees rows app users may never see.

**Example:** Open `tasks`, add “Book venue” and mark it done.

![NovaBase control plane: Table editor](docs/screenshots/studio-table.gif)

[View full-size screenshot](docs/screenshots/studio-table.webp)

#### SQL editor

Run SQL against the database as a superuser. Use the Studio editor for trusted database inspection, not as an app API. SQL access is different from getting records through collection rules. Try changes on a copy, and remember that direct SQLite writes do not fire app record triggers.

**Example:** Run `SELECT COUNT(*) FROM tasks` to check your row count. Start with read-only queries.

![NovaBase control plane: SQL editor](docs/screenshots/studio-sql.gif)

[View full-size screenshot](docs/screenshots/studio-sql.webp)

#### Schema visualizer

See your collections and their relation fields in one diagram. Use relationship edges to plan migrations and understand which collections reference one another; this screen explains the current schema rather than applying a proposed one.

**Example:** Follow the relation from `orders` to `customers` to see how they connect.

![NovaBase control plane: Schema visualizer](docs/screenshots/studio-schema.gif)

[View full-size screenshot](docs/screenshots/studio-schema.webp)

#### Schema change plan

Review the difference between a desired schema and the running schema without applying it. Compare a collection export with the live schema. Review dropped or renamed fields and changed rules with the team; a plan is not a migration or a recovery point. [Setup and details](docs/schema-change-plans.md).

**Example:** Preview a proposed `dueDate` field before shipping a migration.

![NovaBase control plane: Schema change plan](docs/screenshots/studio-schema-plan.gif)

[View full-size screenshot](docs/screenshots/studio-schema-plan.webp)

#### Frontend deploys

Publish a static site release, switch between releases and manage domains, redirects, route cache and image presets. Deploy build output, not source. Stage first, configure route rules and activate an immutable release. The public site origin does not serve Studio or the general API. See [the hosting walkthrough](#frontend-hosting-and-custom-domains). [Setup and details](docs/frontend-deploys.md).

**Example:** Upload the built files for `shop.example`, set a branded 404 and switch releases if the new build is broken.

![NovaBase control plane: Frontend deploys](docs/screenshots/studio-frontend-deploys.gif)

[View full-size screenshot](docs/screenshots/studio-frontend-deploys.webp)

#### Import

Map CSV or JSON columns to fields, dry-run the import and check rollback options. Map input columns to allowed fields, review errors in a dry run, then apply a verified batch. Use the page's import history and review its rollback constraints before relying on undo. [Setup and details](docs/data-import.md).

**Example:** Preview a CSV of customer names and emails before importing it into `customers`.

![NovaBase control plane: Import](docs/screenshots/studio-import.gif)

[View full-size screenshot](docs/screenshots/studio-import.webp)

#### Auto-expiry

Set a time-to-live rule that deletes eligible records after a date field passes. Preview matches first. Set a narrow rule on one collection, keep a backup and check the server's expiry schedule before expecting rows to disappear. It is data deletion, not a visibility toggle. [Setup and details](docs/record-ttl.md).

**Example:** Remove expired invitation rows based on their `expiresAt` date.

![NovaBase control plane: Auto-expiry](docs/screenshots/studio-auto-expiry.gif)

[View full-size screenshot](docs/screenshots/studio-auto-expiry.webp)

#### History

Review saved versions of a record, restore an earlier version or manage draft/publish on supported collections. Use stored snapshots to compare and restore a record. Drafts and published rows have different visibility according to the configured feature and collection rules; history is not a replacement for backups. [Setup and details](docs/record-history.md).

**Example:** Restore yesterday's product description or review a draft before publishing it.

![NovaBase control plane: History](docs/screenshots/studio-history.gif)

[View full-size screenshot](docs/screenshots/studio-history.webp)

#### API reference

Browse callable collection APIs and preview request formats; inspect aggregate queries and export typed client code. Check method, route, auth and filter examples against the current collection schema. [OpenAPI export and drift checking](docs/openapi.md) can catch contract changes in CI; [aggregates](docs/aggregates.md) honor collection list rules. [Setup and details](docs/typed-sdk.md).

**Example:** Open `tasks` to copy a list request, then export TypeScript models for your frontend.

![NovaBase control plane: API reference](docs/screenshots/studio-api.gif)

[View full-size screenshot](docs/screenshots/studio-api.webp)

### 02 Access

#### Authentication

Manage records in app auth collections, such as user accounts and verification status. App users live in auth collections, usually `users`. The superuser that signs into Studio is a separate account. When debugging access, sign in as a disposable ordinary user in a separate session and check the real app request.

**Example:** Find the test account in `users` and check whether its email is verified.

![NovaBase control plane: Authentication](docs/screenshots/studio-auth.gif)

[View full-size screenshot](docs/screenshots/studio-auth.webp)

#### Auth settings

Set sign-in methods, provider options, MFA/OTP and tokens for an auth collection. Choose allowed identity fields and sign-in methods per collection, then set token/MFA options. OAuth needs provider setup and the correct redirect URL; email links and SMS need their configured delivery channels. [Passwordless sign-in](docs/passwordless-sign-in.md) is opt-in. [Setup and details](docs/passkeys.md).

**Example:** Turn on passkeys for `users` after setting the correct HTTPS origin and relying-party ID.

![NovaBase control plane: Auth settings](docs/screenshots/studio-auth-settings.gif)

[View full-size screenshot](docs/screenshots/studio-auth-settings.webp)

#### RLS Policies

Edit per-collection API rules that govern which records a client can list, view, create, update or delete. Rules apply at the record API action level: a locked rule is superuser-only, an empty rule is open, and a filter expression limits the action. Review rules separately for reads and writes. Do not treat hidden fields, a UI button or a public project key as permission enforcement. [Setup and details](docs/policy-templates.md).

**Example:** Let signed-in users read only tasks assigned to them. These are API rules over SQLite, not PostgreSQL RLS.

![NovaBase control plane: RLS Policies](docs/screenshots/studio-policies.gif)

[View full-size screenshot](docs/screenshots/studio-policies.webp)

#### Policy tests

Run saved CRUD access checks using synthetic accounts and records. Save success and denial cases for list, view, create, update and delete as appropriate. Verify real CRUD behavior through fixtures and run the saved matrix again after changing rules or schema. [Setup and details](docs/policy-test-matrix.md).

**Example:** Confirm Alice can edit her task and Bob cannot before changing a rule.

![NovaBase control plane: Policy tests](docs/screenshots/studio-policy-tests.gif)

[View full-size screenshot](docs/screenshots/studio-policy-tests.webp)

#### Workspaces

Manage tenant-scoped teams, roles, documents and private files. Scope documents and private files to the right workspace and assign team roles. Use ordinary app membership rather than sharing a superuser login; test cross-workspace reads and writes. [Setup and details](docs/workspaces.md).

**Example:** Give a project's editor write access without making them an instance admin.

![NovaBase control plane: Workspaces](docs/screenshots/studio-workspaces.gif)

[View full-size screenshot](docs/screenshots/studio-workspaces.webp)

#### App inbox

Publish private, persistent messages with unread state and realtime refresh. Use the inbox when a user should see the message later even if no device was online. Web Push is optional and has separate installation and delivery state. [Setup and details](docs/app-inbox.md).

**Example:** Add an order receipt to one customer's inbox so they can read it the next time they open the app.

![NovaBase control plane: App inbox](docs/screenshots/studio-app-inbox.gif)

[View full-size screenshot](docs/screenshots/studio-app-inbox.webp)

#### Foreground campaigns

Show eligible signed-in users a targeted card or banner while the app is visible. Configure active dates, a server-side audience and a per-user cap. Send a named event from the app. Only acknowledged visible offers count as impressions; conversion events are analytics, not billing proof. [Setup and details](docs/realtime-upgrades.md).

**Example:** After a first successful upload, show a one-time tip. This does not send a push notification.

![NovaBase control plane: Foreground campaigns](docs/screenshots/studio-foreground-campaigns.gif)

[View full-size screenshot](docs/screenshots/studio-foreground-campaigns.webp)

#### Projects

Register Web/PWA, Android and iOS apps by project, download client configs and open the project's separate Messaging tools. Project configs are public coordinates, not sign-in or send credentials. Native push requires its own device and provider setup. Use project-scoped backend sending keys and never ship them to an app. See [Projects and Messaging](#projects-and-messaging). [Setup and details](docs/messaging-console.md).

**Example:** Create an Orders project, copy the Web config and prepare an order update for one test installation.

![NovaBase control plane: Projects](docs/screenshots/studio-web-push.gif)

[View full-size screenshot](docs/screenshots/studio-web-push.webp)

##### Project overview

Register Web, Android and iOS apps and see each platform configuration. Settings come from your own NovaBase host; the downloaded client files are not provider or service-account secrets.

**Example:** Register a Web/PWA and an Android app for Orders.

![NovaBase control plane: Project overview](docs/screenshots/projects-apps.gif)

[View full-size screenshot](docs/screenshots/projects-apps.webp)

##### General settings

Find existing app registrations or download their public configuration again. Set the public App URL before distributing the config.

**Example:** Copy the Web config into a local app when setting up a new developer checkout.

![NovaBase control plane: General settings](docs/screenshots/projects-general-settings.gif)

[View full-size screenshot](docs/screenshots/projects-general-settings.webp)

##### Messaging settings

Configure project VAPID and optional native setup. The clip uses a generated local test fixture. No live provider credentials or sends are shown.

**Example:** Configure an Apple development slot separately from production.

![NovaBase control plane: Messaging settings](docs/screenshots/projects-provider-settings.gif)

[View full-size screenshot](docs/screenshots/projects-provider-settings.webp)

##### Service accounts

Manage private project-scoped sending credentials. The screen explains the key boundary; this clip does not expose a generated key.

**Example:** Give the Orders server a send-only key and keep it in its backend secret store.

![NovaBase control plane: Service accounts](docs/screenshots/projects-service-accounts.gif)

[View full-size screenshot](docs/screenshots/projects-service-accounts.webp)

##### Compose a campaign

Choose a target, notification content and delivery time before reviewing the audience. No delivery occurs until the campaign is confirmed and queued.

**Example:** Prepare an order-ready message for one test user.

![NovaBase control plane: Compose a campaign](docs/screenshots/projects-compose.gif)

[View full-size screenshot](docs/screenshots/projects-compose.webp)

##### Campaigns and installations

Review scheduled campaigns, outcomes and registered installations. Queued, accepted and acknowledged by the app are different states.

**Example:** Check the status of a test campaign from the Messaging tab.

![NovaBase control plane: Campaigns and installations](docs/screenshots/projects-campaigns.gif)

[View full-size screenshot](docs/screenshots/projects-campaigns.webp)

#### Storage

Set where normal record files are stored: local disk or an external S3-compatible bucket such as R2. This setting is where NovaBase stores its own uploads. It is separate from the S3 endpoint you expose to other S3 clients and from the backup destination. Check an upload, read and deletion using disposable files.

**Example:** Keep files local for development and configure a scoped R2 bucket for hosted product images.

![NovaBase control plane: Storage](docs/screenshots/studio-storage.gif)

[View full-size screenshot](docs/screenshots/studio-storage.webp)

#### S3 endpoint

Give your app a NovaBase-hosted S3-compatible API for buckets and objects. Clients sign requests with S3 SigV4. Multipart uploads and ranged downloads are supported within documented limits; do not assume support for every AWS S3 API. Enforce narrow bucket and action access. [Setup and details](docs/s3-endpoint.md).

**Example:** Point an S3 client at your own instance and give it access to one bucket, not instance admin access.

![NovaBase control plane: S3 endpoint](docs/screenshots/studio-s3-storage.gif)

[View full-size screenshot](docs/screenshots/studio-s3-storage.webp)

#### Storage lifecycle

Preview then enable rules for eligible objects and abandoned multipart uploads in the built-in S3 endpoint. Rules apply to the built-in endpoint. Preview by prefix and age first, then verify what was deleted. An external R2 bucket uses its own lifecycle configuration. [Setup and details](docs/s3-endpoint.md).

**Example:** Check which objects under `tmp/` would expire before enabling a cleanup rule.

![NovaBase control plane: Storage lifecycle](docs/screenshots/studio-storage-lifecycle.gif)

[View full-size screenshot](docs/screenshots/studio-storage-lifecycle.webp)

#### Field encryption

Encrypt selected fields at rest and manage the server-side encryption configuration. Keys and protected data have separate recovery requirements. Follow the guide for filtering restrictions and key handling, and verify recovery without exposing the protected value in app logs. [Setup and details](docs/field-encryption.md).

**Example:** Protect a stored reference code, and keep the encryption key in your host's secret store.

![NovaBase control plane: Field encryption](docs/screenshots/studio-field-encryption.gif)

[View full-size screenshot](docs/screenshots/studio-field-encryption.webp)

#### Sessions

See and revoke supported sign-in sessions. Revocation applies to the supported session model for the auth collection. Try it with a disposable app user and confirm the targeted session stops working. [Setup and details](docs/sessions.md).

**Example:** Sign a lost phone out without asking the user to delete their account.

![NovaBase control plane: Sessions](docs/screenshots/studio-sessions.gif)

[View full-size screenshot](docs/screenshots/studio-sessions.webp)

#### Anonymous auth

Let a user start as a guest, then upgrade to a verified account. Configure the guest-enabled auth collection and test both signup and verified upgrade. Use collection rules to scope guest access; a guest is still an application identity, not a global shared account. [Setup and details](docs/anonymous-auth.md).

**Example:** Let a shopper build a cart first, then verify their email at checkout.

![NovaBase control plane: Anonymous auth](docs/screenshots/studio-anonymous-auth.gif)

[View full-size screenshot](docs/screenshots/studio-anonymous-auth.webp)

#### IP firewall

Allow or block networks for the API and Studio. It starts off. Test your current network and proxy configuration before enforcing a rule. Use trusted proxy settings where applicable; ensure an authorized console and health check can still reach the instance. [Setup and details](docs/ip-firewall.md).

**Example:** Allow the admin VPN and health-check network before enabling a deny rule.

![NovaBase control plane: IP firewall](docs/screenshots/studio-ip-firewall.gif)

[View full-size screenshot](docs/screenshots/studio-ip-firewall.webp)

#### Request policy

Review observed routes, simulate app request rules and manage service token gates. Use the simulator and observed API inventory before turning on enforcement. A service token is machine access with its own configuration; it does not replace user authorization or collection rules. [Setup and details](docs/request-policy.md).

**Example:** Simulate a policy requiring an expected service token for a private job route before enforcing it.

![NovaBase control plane: Request policy](docs/screenshots/studio-request-policy.gif)

[View full-size screenshot](docs/screenshots/studio-request-policy.webp)

### 03 Operate

#### Observability

Track request, error and latency trends, and set alert thresholds with Log monitors. Observe several normal intervals before setting a threshold. Monitoring alerts and optional delivery are separate from the evidence in request logs and client-reported event groups. [Setup and details](docs/log-monitors.md).

**Example:** Watch for a rise in HTTP 5xx or reopened crash groups after a release.

![NovaBase control plane: Observability](docs/screenshots/studio-observability.gif)

[View full-size screenshot](docs/screenshots/studio-observability.webp)

#### Live telemetry

Watch short-lived test sessions and recent aggregate client activity without recording event payloads. Use a short-lived session token only in a test client. The feed carries event names and server time, not user IDs or payloads. Stop the session when done and avoid personal data in event names. [Setup and details](docs/realtime-upgrades.md).

**Example:** Send `checkout.review.opened` from your test device and confirm its event name arrives.

![NovaBase control plane: Live telemetry](docs/screenshots/studio-live-telemetry.gif)

[View full-size screenshot](docs/screenshots/studio-live-telemetry.webp)

#### Streams and guards

Set up redacted log streams, API contract checks and script inventory/enforcement. Redacted streams export an allowed subset of events; contract checks compare configured shapes, and Script Guard governs scripts on configured sites. Start with review and observe modes where supported before enforcing restrictions. [Setup and details](docs/native-streams-and-guards.md).

**Example:** Review a changed response against its saved API contract before you deploy it.

![NovaBase control plane: Streams and guards](docs/screenshots/studio-native-guards.gif)

[View full-size screenshot](docs/screenshots/studio-native-guards.webp)

#### Crash reports

Group client-reported errors and inspect stack traces by release. Include the app and exact release in client setup. Group counts are advisory, not a measure of all native crashes; a missing report does not prove a session was healthy. [Setup and details](docs/crash-reports.md).

**Example:** See whether repeated checkout errors started in version `1.4.0`.

![NovaBase control plane: Crash reports](docs/screenshots/studio-crash-reports.gif)

[View full-size screenshot](docs/screenshots/studio-crash-reports.webp)

#### Analytics

Inspect product events, conversion funnels and retention. Define a small set of named events and keep them consistent across releases. Use counts and funnels to ask product questions, not to infer individual user identity or purchase settlement. [Setup and details](docs/analytics.md).

**Example:** Compare how many visitors went from viewing an item to adding it to the cart.

![NovaBase control plane: Analytics](docs/screenshots/studio-analytics.gif)

[View full-size screenshot](docs/screenshots/studio-analytics.webp)

#### Real-user speed

Collect opt-in browser speed data and view aggregate load, responsiveness and layout-shift measures. Use the same-origin client reporter and compare like pages and release windows. Metrics are aggregate estimates from clients that report, not a synthetic benchmark or a count of every visit. [Setup and details](docs/real-user-speed.md).

**Example:** Check whether the median load time changed after replacing an oversized hero image.

![NovaBase control plane: Real-user speed](docs/screenshots/studio-real-speed.gif)

[View full-size screenshot](docs/screenshots/studio-real-speed.webp)

#### Request traces

Follow sampled requests through HTTP, functions and supported background deliveries. Use the route and trace details to follow sampled activity. A missing trace may be sampling, not missing work; compare it with the request log or delivery history before concluding a job failed. [Setup and details](docs/request-traces.md).

**Example:** Check whether a slow order update spent time in the function or its delivery path.

![NovaBase control plane: Request traces](docs/screenshots/studio-request-traces.gif)

[View full-size screenshot](docs/screenshots/studio-request-traces.webp)

#### SQLite advisor

Review observed read latency and candidate indexes; it does not auto-create an index. Collect representative reads first. Review the suggested index and its write/storage cost, then measure again after applying a migration on a copy. [Setup and details](docs/sqlite-advisor.md).

**Example:** Check a frequently used `orders` status filter before adding an index in a migration.

![NovaBase control plane: SQLite advisor](docs/screenshots/studio-sqlite-advisor.gif)

[View full-size screenshot](docs/screenshots/studio-sqlite-advisor.webp)

#### Feature flags

Roll out a boolean feature to a stable percentage and roll it back if needed. Use stable assignment for staged rollout. Rolling back the flag changes future evaluations; it does not revert records already written by the feature. [Setup and details](docs/feature-flags.md).

**Example:** Enable the new checkout button for 5% of the audience before widening the rollout.

![NovaBase control plane: Feature flags](docs/screenshots/studio-feature-flags.gif)

[View full-size screenshot](docs/screenshots/studio-feature-flags.webp)

#### Remote config

Version JSON settings, stage activation and run sticky A/B experiments. Treat app config values as readable by the target clients. Keep secrets on the server, stage a version and verify the client's activation path before depending on live config changes. [Setup and details](docs/remote-config.md).

**Example:** Prepare a new free-shipping message and activate it when the app is ready.

![NovaBase control plane: Remote config](docs/screenshots/studio-remote-config.gif)

[View full-size screenshot](docs/screenshots/studio-remote-config.webp)

#### Live queries

Watch a filtered, sorted and limited record list and keep its first page current. Configure a predictable sort and a small result limit. A change can affect membership or order, not just a field in one visible row. The app-side list still follows access rules. [Setup and details](docs/live-queries.md).

**Example:** Keep the ten newest open tasks visible and refill the list when one is completed.

![NovaBase control plane: Live queries](docs/screenshots/studio-live-queries.gif)

[View full-size screenshot](docs/screenshots/studio-live-queries.webp)

#### Geo search

Find permitted records near a point using a geoPoint field. Add a geoPoint field and choose the distance around supplied coordinates. Test that a nearby record that the caller cannot list does not appear. [Setup and details](docs/geo.md).

**Example:** Show pickup locations within a few kilometers of a customer.

![NovaBase control plane: Geo search](docs/screenshots/studio-geo-search.gif)

[View full-size screenshot](docs/screenshots/studio-geo-search.webp)

#### Studio logs

Inspect request and audit activity without leaving Studio. Filter to the relevant window and status first. Request logs help explain traffic; the Dashboard audit view is for recorded changes. Avoid logging credentials or personal payloads in app code.

**Example:** Check which request followed a failed sign-in attempt.

![NovaBase control plane: Studio logs](docs/screenshots/studio-logs.gif)

[View full-size screenshot](docs/screenshots/studio-logs.webp)

#### Realtime

Inspect live record events as they arrive. The viewer shows event traffic for troubleshooting. App subscriptions should use ordinary auth, handle reconnects and reload or use replay where the channel supports it. Voice and video use WebRTC, not this event stream. [Setup and details](docs/realtime-upgrades.md).

**Example:** Open the viewer, edit a task in another session and observe the update.

![NovaBase control plane: Realtime](docs/screenshots/studio-realtime.gif)

[View full-size screenshot](docs/screenshots/studio-realtime.webp)

#### Calls

Check media listener status and manage private WebRTC rooms and room membership. A room is an allowlist of auth collection and record IDs. An explicit member still needs a valid app token. Adding someone does not ring their device. See [media and signaling](#webrtc-calls). [Setup and details](docs/calls.md).

**Example:** Create a support room for a customer and an agent, then have both join through your app's Call SDK UI.

![NovaBase control plane: Calls](docs/screenshots/studio-call-rooms.gif)

[View full-size screenshot](docs/screenshots/studio-call-rooms.webp)

#### Backups

Create and restore snapshots, schedule backups and inspect recovery options. A file or snapshot on the same disk is vulnerable to disk loss. Schedule a separate copy, keep required keys safe and prove a restore on a separate instance before changing production. [Setup and details](docs/point-in-time-recovery.md).

**Example:** Take a backup before an upgrade, then verify it and test restoring to a separate instance.

![NovaBase control plane: Backups](docs/screenshots/studio-backups.gif)

[View full-size screenshot](docs/screenshots/studio-backups.webp)

### 04 Extend

#### Platform

Find feature status and controls for API keys, hooks, AI guardrails and other platform integrations. Review what is available, enabled or needs credentials on this host. Use narrow integration permissions and test with disposable data before enabling anything for customers.

**Example:** Check whether an integration is configured before wiring it into your app.

![NovaBase control plane: Platform](docs/screenshots/studio-platform.gif)

[View full-size screenshot](docs/screenshots/studio-platform.webp)

#### Edge functions

Work with NovaFunctions, trusted server-side JavaScript hooks and their egress rules. NovaFunctions run trusted server code. Define the endpoint's authorization and timeout, declare the external hosts it may reach, and pass only the secrets it requires. For scoped JavaScript without network or host objects, review NovaWorkers instead.

**Example:** Add a `format_receipt` function that formats a receipt for an authorized app user.

![NovaBase control plane: Edge functions](docs/screenshots/studio-functions.gif)

[View full-size screenshot](docs/screenshots/studio-functions.webp)

#### NovaWorkers

Set up scoped JavaScript, persistent room state and staged releases without a worker provider. Publish immutable worker source before activating it. Configure explicitly named SQLite, storage or queue bindings; the worker cannot open arbitrary tables or perform arbitrary outbound networking. Do not use the in-process runtime as isolation for untrusted code. [Setup and details](docs/novaworkers.md).

**Example:** Try a new checkout worker release on 5% of traffic and roll back if it misbehaves.

![NovaBase control plane: NovaWorkers](docs/screenshots/studio-nova-workers.gif)

[View full-size screenshot](docs/screenshots/studio-nova-workers.webp)

#### Tunnel and mail

Find setup and status information for NovaTunnel and inbound Mail Hooks. Tunnel relay and connector run separately. NovaTunnel sends public HTTP traffic to an app through an outbound connector; inbound Mail Hooks accept mail for configured recipients and spool function jobs. Neither provisions DNS or a public server. The Studio page is not a live tunnel process manager. [Setup and details](docs/novatunnel.md).

**Example:** Publish your local catalog through your dedicated tunnel relay, or route inbound support mail to a ticket function.

![NovaBase control plane: Tunnel and mail](docs/screenshots/studio-transports.gif)

[View full-size screenshot](docs/screenshots/studio-transports.webp)

#### Workflows

Define durable steps, timers and human approval gates. Save state between steps and keep external effects retry-safe. Define what happens when a timer fires or an approval is denied; a human approval gate is not an automatic green light. [Setup and details](docs/durable-workflows.md).

**Example:** Wait for approval before a multi-step fulfillment workflow continues.

![NovaBase control plane: Workflows](docs/screenshots/studio-workflows.gif)

[View full-size screenshot](docs/screenshots/studio-workflows.webp)

#### Local triggers

Queue a local NovaFunction or workflow when a selected record changes. Configure the event, filter and target together. The record write and queued event commit together; direct raw writes do not fire the trigger. Reuse event IDs to make the target safe to retry. [Setup and details](docs/realtime-upgrades.md).

**Example:** On the first transition of an order to `paid`, queue an idempotent fulfillment job.

![NovaBase control plane: Local triggers](docs/screenshots/studio-local-triggers.gif)

[View full-size screenshot](docs/screenshots/studio-local-triggers.webp)

#### Prompt tests

Compare pinned prompt versions with saved render or replay cases. Version both the prompt and its saved expectations. Compare outputs on representative fixed cases before rollout; do not include customer secrets or raw private data in fixtures. [Setup and details](docs/prompt-regressions.md).

**Example:** Check that a receipt summarizer still returns the expected JSON fields before switching versions.

![NovaBase control plane: Prompt tests](docs/screenshots/studio-prompt-tests.gif)

[View full-size screenshot](docs/screenshots/studio-prompt-tests.webp)

#### NovaBase

Explore the NovaBase-specific toolkit and shortcuts to its APIs and features. Use the specialized pages for day-to-day configuration. The [feature reference](docs/feature-reference.md) maps APIs and optional features that have no separate sidebar page.

**Example:** Locate the queues or search tools when adding a background job or a search box.

![NovaBase control plane: NovaBase](docs/screenshots/studio-novabase.gif)

[View full-size screenshot](docs/screenshots/studio-novabase.webp)

### Logs

Search and filter request logs for traffic and errors. Use the matching time, route and status to narrow a problem, then check the corresponding job, trace or integration if needed.

**Example:** Find an HTTP 500 around the time a test request failed.

![NovaBase control plane: Logs](docs/screenshots/admin-logs.gif)

[View full-size screenshot](docs/screenshots/admin-logs.webp)

### Settings

Configure the instance, not the accounts that sign into your app. The three settings groups are **System**, **Sync**, and **Debug**.

**Example:** Enter the correct HTTPS App URL before you configure mail or register a mobile app.

![NovaBase control plane: Settings opens on Application](docs/screenshots/admin-settings.gif)

[View full-size screenshot](docs/screenshots/admin-settings.webp)

#### Application

Configure instance-wide application details including name and App URL. A base URL is configuration, not provisioning. DNS, HTTPS and routing must already work from a client device.

**Example:** Set the public base URL so verification links point to the right HTTPS host.

![NovaBase control plane: Application](docs/screenshots/admin-settings.gif)

[View full-size screenshot](docs/screenshots/admin-settings.webp)

#### Mail settings

Configure outbound SMTP and sender details for NovaBase mail. Use your provider's port and TLS mode and keep credentials private; reading a health status is not proof of inbox delivery.

**Example:** Send a verification message to an account you control and check that it arrives.

![NovaBase control plane: Mail settings](docs/screenshots/admin-settings-mail.gif)

[View full-size screenshot](docs/screenshots/admin-settings-mail.webp)

#### Files storage

Configure the record file backend, including an S3-compatible endpoint. Check the exact endpoint, bucket permissions and upload/read works before migrating any data.

**Example:** Use an R2 bucket to keep user uploads separate from the VM's disk.

![NovaBase control plane: Files storage](docs/screenshots/admin-settings-storage.gif)

[View full-size screenshot](docs/screenshots/admin-settings-storage.webp)

#### Server backups

Create, schedule and restore backups, and configure a separate backup destination. Protect backups and any needed keys; check whether an external file bucket needs its own copy or recovery plan.

**Example:** Keep a pre-upgrade backup and restore it into a disposable instance.

![NovaBase control plane: Server backups](docs/screenshots/admin-settings-backups.gif)

[View full-size screenshot](docs/screenshots/admin-settings-backups.webp)

#### Crons

Inspect registered cron jobs, schedules and available run controls. A manual run can affect real data. Confirm the job's current behavior and destination before using it on production.

**Example:** Review when the next scheduled maintenance job runs.

![NovaBase control plane: Crons](docs/screenshots/admin-settings-crons.gif)

[View full-size screenshot](docs/screenshots/admin-settings-crons.webp)

#### Export collections

Copy collection definitions for versioning or transfer. This is a schema export, not a replacement for backing up rows, files or secrets.

**Example:** Commit a schema export along with a migration review.

![NovaBase control plane: Export collections](docs/screenshots/admin-settings-export-collections.gif)

[View full-size screenshot](docs/screenshots/admin-settings-export-collections.webp)

#### Import collections

Apply collection definitions from a verified schema export. Review the schema before applying it and back up the target. Use Studio → Import for CSV/JSON records, not schema definitions.

**Example:** Recreate a known set of tables in a fresh test instance.

![NovaBase control plane: Import collections](docs/screenshots/admin-settings-import-collections.gif)

[View full-size screenshot](docs/screenshots/admin-settings-import-collections.webp)

#### SQL console

Inspect the database with the classic administrative SQL tool. This is privileged access. Prefer test data or a copy for experiments and do not bypass application rules by exposing the console to end users.

**Example:** Run a read-only count against a test collection.

![NovaBase control plane: SQL console](docs/screenshots/admin-settings-sql.gif)

[View full-size screenshot](docs/screenshots/admin-settings-sql.webp)

## From local test to a hosted app

### SQLite and SQL

The database runs inside the NovaBase process. A collection is the schema and API surface for app records; a base collection holds ordinary data, while an auth collection holds accounts. Relations tie records together. The API adds authentication, rules, filtering and realtime behavior on top of SQLite. Separate your application's list and view rules, and commit schema changes as migrations alongside the app.

For the `tasks` example, use **Studio → Build → SQL editor** to inspect the database as an admin:

```sql
SELECT done, COUNT(*) AS task_count
FROM tasks
GROUP BY done;
```

Use **API reference** to produce the app-facing request instead of giving your app SQL access. For production, review [migration rehearsal and backup verification](docs/sqlite-recovery.md), [read-only snapshots](docs/sqlite-replica.md), [aggregate rules](docs/aggregates.md) and [SQLite tuning](docs/sqlite-advisor.md). [Database screenshots](#table-editor) · [SQL editor screenshot and clip](#sql-editor)

### Authentication and rules

Create an auth collection for app accounts. In its auth settings, choose the allowed methods and require verification or MFA where your app needs it. Configure SMTP before testing verification and resets. OAuth needs a registered app and correct callback at the provider; WebAuthn needs an appropriate relying-party ID and HTTPS origin. Studio is reserved for superusers and is not your customer sign-in page.

For example, if `tasks.owner` is a relation to `users`, set the list and view rules to `@request.auth.id != "" && owner = @request.auth.id`. Decide how create/update will enforce ownership separately; a read rule does not protect writes. Use **Policy tests** to try a permitted read and an attempted cross-account read. The term **RLS Policies** in Studio refers to collection request rules, not PostgreSQL row-level security or direct database access. [Authentication](#authentication) · [Auth settings](#auth-settings) · [RLS Policies](#rls-policies) · [Policy tests](#policy-tests)

### Frontend hosting and custom domains

Build your static app with its own build tool. ZIP the build output with `index.html` at the root, then stage and activate it in **Studio → Build → Frontend deploys**. NovaBase serves the result; it does not run your framework's build or a server-side rendering process. Set `NOVABASE_FRONTEND_HOST` to a dedicated content origin, keep it separate from Studio and preserve the incoming `Host` header at your ingress. A staged ZIP does not serve traffic until you activate it. Use release switching for rollback; it does not revert database changes.

**Example:** Stage a new storefront, preview a redirect from `/old` to `/new`, and activate it. Add a branded 404 that still returns HTTP 404. If the build is broken, reactivate the previous release. [Frontend deploys clip and screenshot](#frontend-deploys) · [Deployment and web rules guide](docs/frontend-deploys.md)

### DNS and networking

![NovaBase Custom domains shows a demonstration hostname, its pending DNS status and required DNS records](docs/screenshots/dns.gif)

[View full-size screenshot](docs/screenshots/dns.webp)

**Inbound:** DNS points clients to your ingress; it does not open a firewall or create a TLS certificate. For a custom frontend hostname, configure the trusted ingress target or IPs, add the TXT ownership record and the required CNAME or A/AAAA records at your DNS provider, then click **Check DNS**. Choose native ACME, an imported certificate, or TLS at your own reverse proxy according to the [custom domain guide](docs/frontend-deploys.md#host-your-own-domain). Keep the admin origin private or appropriately restricted.

**Outbound:** The server normally uses the operating system resolver on ordinary desktop/server installs. NovaBase can select Android DNS with configurable fallbacks for Android-native builds and supported Android-hosted Linux environments, including AGT when the process detects the Android host. This affects SMTP, object storage and webhooks. Check the guide if the Linux environment hides Android detection. Liveness at `/api/health` does not mean that external DNS or SMTP works. Check authenticated health diagnostics and run an actual application test. [Outbound DNS and email guide](docs/android-dns-and-mail.md)

**Example:** Attach `shop.example.test` in a local fixture to see the generated TXT/routing values. On your own real domain, publish the values in your DNS provider, check the routing and certificate from another network, and leave the admin domain separate. The screenshot shows pending test records, not a live domain.

### SMTP and email

**Send** from Settings → Mail settings. Configure the sender address, hostname, port, TLS mode and authentication from your SMTP provider. Confirm with a verification or reset mail to a test account you control. Login alerts, verification and reset mail use a bounded background queue so a delivery outage does not block a valid login; this queue is not durable across restarts. Use the log and the recipient inbox to verify delivery. [Mail settings screenshot and clip](#mail-settings) · [Auth mail behavior](docs/android-dns-and-mail.md#auth-mail-and-health)

**Receive** through the separate opt-in Mail Hooks listener. Configure exact envelope-recipient routes, a reachable SMTP path and STARTTLS as needed. Accepted messages can spool durable local NovaFunction jobs. It is not a general mail server or a relay. **Example:** Route `support@yourdomain` to a trusted function that creates a ticket; start with a local listener and test fixtures, then check whether your hosting provider allows public inbound SMTP. [Tunnel and mail screenshot and clip](#tunnel-and-mail) · [Mail Hooks setup](docs/mail-hooks.md)

### S3 and Cloudflare R2

There are three separate choices. **Files storage** decides where NovaBase puts its own uploads: disk or an external S3-compatible bucket. **Backups** can use a separate external bucket and schedule. **S3 endpoint** is NovaBase acting as the storage server for your apps. That last option does not use an R2 subscription and has its own feature limits and credential scopes.

**Example:** Put product uploads in an R2 bucket configured under Files storage and give the server a credential scoped to that bucket. Store backups under a separate, more restricted bucket or copy them off the host. If serving your own S3 endpoint, first test a multipart upload using a test bucket and configure lifecycle rules in preview mode. [Files storage](#files-storage) · [S3 endpoint](#s3-endpoint) · [Storage lifecycle](#storage-lifecycle) · [S3 API and limits](docs/s3-endpoint.md)

### Backups and restore

Schedule backups and keep at least one copy away from the instance. Know what you protect: data directory, external uploads if separate, and any keys or restore configuration needed to read the data. Use backup verification and test recovery on a disposable instance before making upgrades or schema changes. Point-in-time recovery is an opt-in SQLite WAL archive and recovery flow, not a live read replica or a substitute for off-host copies.

**Example:** Before changing your `orders` schema, save a backup, verify it, restore it into a separate instance and check a known order and attached file. [Studio Backups screenshot and clip](#backups) · [Server backup settings](#server-backups) · [Recovery verification](docs/sqlite-recovery.md) · [Point-in-time recovery](docs/point-in-time-recovery.md)

### Realtime kit

NovaBase's realtime record stream is **server-sent events (SSE)**, not WebRTC media. Clients subscribe using ordinary app authorization. Use stream-friendly proxy settings and plan for reconnects. For example, open the app in two browser tabs, update a permitted task in one, and let the other update the list. Then take one tab offline, add an item to its local outbox, reconnect and handle success or a conflict explicitly.

```mermaid
flowchart TD
    W[App writes a record] --> R{Collection rules allow it?}
    R -->|No| D[Reject the write]
    R -->|Yes| T[Commit the SQLite transaction]
    T --> S[Authorized realtime subscribers]
    T --> J[Matching local trigger queues a job]
    S --> L[App updates a list or reconciles on reconnect]
    J --> F[Function or workflow handles its event ID]
```

| Tool | Simple example | What to check |
| --- | --- | --- |
| [Record events](#realtime) and [Live queries](#live-queries) | Keep a sorted list of the ten newest open tasks in sync. | Rules still apply; reconnect and refill reliably. |
| [Presence](docs/presence.md) and [broadcast](docs/broadcast-recovery.md) | Show who is active in a named room and replay supported missed chat broadcasts. | Authorize each room/channel; use cursor replay where available and respect its bounds. |
| [Offline watch and sync](docs/offline-sync.md) | Save field edits offline and commit a batch when back online. | Opt in collections; handle revisions, pending states, conflicts and idempotent retries. |
| [Remote Config](#remote-config) and [foreground campaigns](#foreground-campaigns) | Stage an app message, then show a tip after the user finishes an upload. | Clients activate config intentionally; foreground campaigns do not wake a closed app. |
| [Local triggers](#local-triggers) and [live telemetry](#live-telemetry) | Queue a local handler after a paid order and watch a test event come in. | Design idempotent handlers; avoid personal data in telemetry events. |

Start with the [realtime integration guide](docs/realtime-upgrades.md). Some app modules are served by your own NovaBase instance under `/_/novabase/`, including the `@novabase/client` archive from that instance.

### Projects and Messaging

Start with a project and an app auth collection. Register Web/PWA, Android or iOS clients, then copy or download their public config. Do sign-in and push permission in your own app. Web Push is separate from the persistent inbox, and mobile registration still needs the provider or distributor you choose. Configure only your intended transports. A project-scoped sending credential belongs on your backend, never in a mobile bundle, web config or screenshot.

**Example:** Register the Orders web app, subscribe one signed-in test user through the app, and compose an “Order ready” campaign in the project's Messaging tab. Review the target before confirming. The delivery status distinguishes transport acceptance from app receipts or opens; it does not prove a notification appeared. [Project setup](docs/messaging-console.md) · [Web Push](docs/web-push.md) · [FCM, APNs and UnifiedPush](docs/native-notification-transports.md)

### WebRTC calls

**Available:** Private member-only rooms, the browser Call SDK, camera/microphone, screen sharing in place of the camera, a built-in selective forwarding unit (SFU), and authenticated TURN. **Planned:** [Business Meeting and Personal Call UI starters](docs/calls/templates.md), inviting/ringing signals, adaptive group delivery and optional end-to-end encryption. The starter images are designs, not screens from a shipping call template. Media is encrypted between participant and SFU; the SFU terminates that encryption. There is no built-in recording or end-to-end media encryption in this version.

```mermaid
flowchart LR
    A[Signed-in app user] -->|HTTPS: room check and signaling| N[NovaBase Calls]
    N -->|Member joins| C{Direct media path available?}
    C -->|Yes| S[Local WebRTC SFU]
    C -->|No| T[Authenticated TURN relay]
    T --> S
    S -->|Forward audio and video| B[Other room members]
```

**Example:** Enable Calls with `NOVABASE_CALLS=1`; configure a reachable IPv4 media address. Create a support room containing two app users, then use `/api/calls/client.mjs` from your app to join both users with their normal tokens. On an internet host, serve signaling over HTTPS and provide SFU UDP `50000` and TURN UDP/TCP `3478` by default (optional TURN TLS/TCP `5349`). An HTTP reverse proxy or NovaTunnel cannot forward that UDP media. Test both direct and relay paths from different networks before relying on it. Your host pays in CPU, bandwidth and any provider egress charges; there is no NovaBase media-provider plan. [Calls screenshot and clip](#calls) · [Ports, SDK, limits and sizing](docs/calls.md)

### Analytics, real-user speed and streams

Use **Analytics** for named product events and funnels, **Real-user speed** for aggregate browser-observed load and responsiveness, **Crash reports** for grouped client-reported errors, and **Observability** for server request patterns and monitor thresholds. They measure different things. A request rate is not user retention, a browser timing percentile is not a synthetic load test, and an error count depends on which clients reported. Start with small opt-in event sets and compare the same release and time range.

**Example:** After a storefront change, check whether more clients reached `checkout_started`, whether the same release's page speed changed and whether crash groups reopened. Review requests or sampled traces to investigate the cause. For trusted log collection, configure a redacted HTTPS Log Stream destination that acknowledges batches and deduplicates retries. Use Contract Guard to check a changed API shape and Script Guard for inventory or enforcement on configured static sites. [Analytics](#analytics) · [Real-user speed](#real-user-speed) · [Streams and guards](#streams-and-guards) · [Stream and guard setup](docs/native-streams-and-guards.md)

### NovaWorkers, edge functions and workflows

| Tool | Use it for | Operator choice |
| --- | --- | --- |
| [NovaWorkers](#novaworkers) | Scoped JavaScript request handlers, SQLite-backed stateful rooms and stable/canary code versions. | Enable the runtime, publish a version, configure access and add only the named bindings it needs. It is in-process, not a hard security boundary against untrusted code. |
| [Edge functions / NovaFunctions](#edge-functions) | Trusted JavaScript endpoints on this NovaBase instance or functions invoked from local jobs. | Define and test auth, use specific egress and server-managed secrets, and do not confuse “edge” with a global network of deployed workers. |
| [Workflows](#workflows), queues and [local triggers](#local-triggers) | Durable work that can resume between steps, wait on timers or require approval. | Define retry behavior and use idempotency IDs for external effects. A job being queued does not mean it succeeded. |

**Worker example:** Publish a checkout handler with one scoped SQLite binding. Open its route to signed-in users from one auth collection. Put version 2 on a 5% canary and promote it only after checking results. A code rollback does not roll back stored state. [Runtime, rollout and room API guide](docs/novaworkers.md)

**Function/workflow example:** Use a trusted NovaFunction to format a receipt. Let a matching local trigger start a durable workflow only when an order becomes paid. If the workflow needs an external provider, scope the egress and credentials on that function; make the fulfillment step safe to retry. [Workflows](docs/durable-workflows.md) · [Local trigger behavior](docs/realtime-upgrades.md#local-record-triggers) · [NovaFunctions API and settings](docs/feature-reference.md)

### NovaTunnel

Run the relay on a reachable HTTPS host with an appropriate certificate and a DNS name you control. The local connector on your PC or phone dials out to that relay, then forwards requests to one loopback app. Keeping the connector outbound avoids exposing an inbound port on that device. A tunnel lets visitors reach the selected app, so do not point it to Studio or assume the app becomes authenticated automatically. The relay handles HTTP and HTTP/1.1 WebSocket traffic, not arbitrary TCP or UDP.

**Example:** Keep a catalog preview at `127.0.0.1:3000` on your PC and connect it to your dedicated `preview.example.test` relay host. Keep the connector token in your server secret store, protect the app if it should not be publicly readable, and use a separate origin from admin. Studio provides guidance, not a live relay controller. [Tunnel and mail screenshot and clip](#tunnel-and-mail) · [NovaTunnel setup and limits](docs/novatunnel.md)

## SDKs, extensibility and further reading

| Starting point | Where to look |
| --- | --- |
| App API | [API reference page](#api-reference), [OpenAPI export](docs/openapi.md), [generated TypeScript](docs/typed-sdk.md) and [aggregation](docs/aggregates.md) |
| Browser and mobile clients | [JavaScript source modules](clients/javascript), [Dart client](clients/dart), [Python client](clients/python/README.md). Upstream JS and Dart clients remain usable for compatible core endpoints. |
| App intelligence | [Full-text, vector and hybrid search; AI integrations, prompt library, MCP and platform tooling](docs/feature-reference.md) |
| Storage and performance | [Vector buckets](docs/vector-buckets.md), [local file versions](docs/local-file-versions.md), [read benchmark](docs/turbo-benchmark.md) and [write benchmark](docs/turbo-write-benchmark.md). The Turbo Engine X100 name is not a speed guarantee. |
| Integration checks | [Local testing fixtures](examples/local-testing/README.md), [browser tests](ui/tests) and [contributing](CONTRIBUTING.md) |

### Embed in a Go program

Import `github.com/segz7448/novabase` and register your routes before `app.Start()`. The [standalone application](examples/base/main.go) wires the bundled plugins; if you embed the core directly, register the plugins your program needs. The CLI, data directory and APIs can change before 1.0. Back up before upgrading and check the [release notes](RELEASE-NOTES.md) for the build you use.

## License and attribution

[![Nova Inc. animated logo](assets/nova-inc-logo.svg)](https://license.novamail.store)

NovaBase's original code is licensed under the [Nova All-purpose Software License (NASL), Version 1.0](LICENSE). The [inherited license](LICENSE.md), [NOTICE](NOTICE) and [third-party notices](THIRD-PARTY-NOTICES.txt) explain the licenses and attribution that apply to inherited code and dependencies.
