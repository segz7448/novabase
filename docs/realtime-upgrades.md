# Realtime in NovaBase

These paths run in NovaBase with SQLite and the existing realtime connection. They do not require an external service or send background notifications.

| Upgrade | Where to use it |
| --- | --- |
| Online/offline watch | Browser or native Dart [offline SDK](offline-sync.md) |
| Stable, limited lists | [Live queries](live-queries.md), including the Studio first-page inspector |
| Remote Config updates | [Config watcher](remote-config.md) with explicit activation |
| Last-seen and disconnect cleanup | [Named presence rooms](presence.md) with opt-in and expiring leases |
| Local record triggers | Studio → Extend → Local triggers |
| Foreground campaigns | Studio → Access → Foreground campaigns |
| Live telemetry and crash alerts | Studio → Operate → Live telemetry and Observability |
| Atomic offline change sets | [Offline sync endpoint and outbox](offline-sync.md) |

The browser modules are available individually under `/_/novabase/` and in the same instance's `@novabase/client` archive. For example, `@novabase/client/livequery` and `@novabase/client/offline` expose the same helpers.

## Local record triggers

In Studio, choose a base collection, a create/update/delete event, and a NovaFunction or workflow. Optionally filter on a simple field. `Only when the field becomes this value` excludes updates that leave the field unchanged at its matching value. With no condition, every write of the selected type matches. The condition compares the field's string representation. Access is superuser-only. System collections, auth collections, and hidden/system fields are excluded.

For an order changing to `paid`, use `update`, field `status`, equals `paid`, and select the transition checkbox. Set the target to a deployed local `fulfill_order` function. It receives `ctx.body` with `eventId`, `bindingId`, `recordId`, `collectionId`, `event`, and `eventMs`. The event carries IDs and metadata, not a copy of the record. A workflow gets `{event, configuredInput}` in its input. The function runs with the same system authority as other queue-driven functions; only a superuser can configure this binding.

A matching app write and its queued event are committed together. A rolled-back write or direct raw SQLite write does not create a job. `GET /api/novabase/record-triggers/history` shows attempt outcomes; retries reuse the same event ID. A workflow start is deduped by that ID. A function may be retried after a crash or lost completion; make its side effects idempotent using the event ID. Editing or pausing a binding stops pending deliveries created under its previous configuration. A run already in progress is not interrupted.

## Foreground campaigns

Create a draft first. Enter the trigger event, a user collection, optional audience rule, visible dates, display cap, title, message, and banner/card style. Enable it when ready. Target rules run on the server and are never included in the app response. Use a server-managed field for any audience distinctions you want to trust. The SDK checks whether the page is visible and uses the signed-in account; use `setOptOut(true)` to turn off campaigns for that account across devices. The optional link must be HTTPS or a path on the current site. Messages are plain text.

```js
import { novaBaseForeground, mountForegroundCard } from '@novabase/client/foreground';
const tips = novaBaseForeground(client);
await tips.event('upload.finished', {
    render: (content, clicked) => mountForegroundCard(document.querySelector('#in-app-tip'), content, clicked),
});
// Optionally choose a conversion event in Studio and call it from the app:
await tips.event('help.completed');
```

The server reserves at most the configured number of displays per account and campaign, including concurrent requests. Only acknowledged visible displays count as impressions. An offer the app fails to display still uses a cap slot; this avoids showing extra copies after dropped acknowledgments. Duplicate receipt submissions do not add another impression or click. The configured conversion event is attributed once to the latest displayed receipt for that campaign in the past seven days. The events are client-reported product metrics, not evidence of a purchase or trusted billing events.

## Live telemetry and release alerts

In **Live telemetry**, create a test session and copy its token to a test client only. The token expires in 15 minutes and is revoked by **Stop session**. A session supports 500 events. The feed contains event names and server time, not user IDs, payloads or URLs. Avoid personal data even in event names. The SDK keeps the token in memory; do not put it in a URL or commit it to your app.

```js
import { novaBaseDebugTelemetry } from '@novabase/client/telemetry';
const testEvent = novaBaseDebugTelemetry(testToken);
await testEvent('checkout.review.opened');
```

The Studio activity panel shows aggregate analytics events, distinct visitors, and versioned crash/reopen report counts from roughly the last five minutes. In **Observability → Log monitors**, choose **Client crash reports** for a count spike or **Reopened client errors** for resolved groups that reopen. Enter the app and exact release used in your crash reporter, a window, and a threshold. A firing/recovery transition shares existing monitor history and optional `monitor-notify.*` queue delivery. Reports from other releases do not count. These are report counts, not a crash rate or a native fatal crash guarantee; browser clients may lose events and public crash-report endpoints receive client-reported data. Alerts generated from those endpoints are advisory.

## Verification

Build the Studio UI and a fresh binary, then run `node ui/tests/realtime-upgrades-smoke.mjs /path/to/novabase /optional/screenshot-directory`. It starts an isolated loopback server, launches Chromium, and verifies all eight features, including rollback, an aborted request after commit, and process restart. No real customer accounts, Firebase project, or mobile push providers are needed. Run the native Linux Dart fixture with `NOVABASE_DART=/path/to/dart python3 examples/local-testing/offline_server_only.py /path/to/novabase` after `dart pub get` in `clients/dart`.
