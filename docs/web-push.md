# NovaBase notifications and Web Push

NovaBase owns the inbox, subscription records, authorization, SQLite outbox, retries, and delivery history. No Google or Apple account is needed to run the core, use realtime inbox updates, or use standards-based Web Push. A browser's push service still carries its Web Push messages. On iOS, Web Push is for a supported app added to the Home Screen. It is not the native APNs adapter.

Open **Studio > Access > Projects > Messaging** to queue a notification, manage the VAPID public key and browser subscriptions, and check recent delivery states. App receipt counters measure only callbacks the app opted to report. A missing callback means unknown.

## Browser subscription and VAPID

Serve your app on the same origin as NovaBase, over HTTPS in production. The binary serves `/nb-push-sw.js`; the module supports a signed-in, app-user NovaBase client:

```js
import { novaBasePush } from '/_/novabase/push.mjs';
const push = novaBasePush(pb, { receipts: true }); // receipts are off by default
if (push.supported()) {
  push.listen(); // optional: report receipts without prompting
  // When the user clicks Enable notifications:
  const { id, subscription } = await push.subscribe();
}
// On explicit opt-out or before signing out of a shared browser:
// await push.unsubscribe();
```

Call `subscribe()` after an existing subscriber signs in to renew its registration, or expose it behind an enable button for a new subscriber. The client compares the installed key with the active key and renews the browser subscription if they differ. The service worker passes its negotiated key when replacing a subscription. A worker without an authenticated window cannot report a receipt. Permission denied, OS suppression, offline devices, and a closed app can all limit observed delivery.

`GET /api/novabase/push/vapid-key` returns the active public key. On first use a P-256 pair is generated and stored in SQLite. `NB_VAPID_PRIVATE_KEY` supplies your own 32-byte base64url scalar; `NB_VAPID_PUBLIC_KEY` is optional and checked against it. `NB_VAPID_SUBJECT` sets a contact URI; set it to a real HTTPS or `mailto:` contact in production. Keep private keys and database backups private.

Studio rotation applies only to database-owned keys. Already-bound subscriptions continue to use their original private key; the new key is advertised for new registrations. A browser must actually subscribe with the new public key before its endpoint can use that key. When replacing an environment-supplied key, keep the old environment in service until clients can re-register, or plan for old registrations to require renewal. Database keys are retained to serve pinned endpoints. Normal rotation is not emergency revocation. If an old key is compromised, pause dispatch and have affected devices unregister and re-register against a new pair before resuming.

Authenticated app users can call:

- `POST /api/novabase/push/subscriptions` with `PushSubscription.toJSON()` plus `applicationServerKey`, the public key the browser used. Include `endpoint`, `keys.p256dh`, `keys.auth` and optional `expirationTime`. Send the key explicitly in new integrations. Existing clients that omit it keep the binding of known endpoints.
- `GET /api/novabase/push/subscriptions` for their own subscriptions. A superuser can list all with `collection` and `recipient` filters.
- `DELETE /api/novabase/push/subscriptions/{id}`, or `DELETE /api/novabase/push/subscriptions?endpoint=...`, to remove a registration. A shared device that changes account must authenticate again; NovaBase requires the endpoint's encryption keys for rebinding and assigns a new installation ID so the previous account's queued work cannot use the new binding.

Dispatch makes validated HTTPS requests on port 443, checks DNS answers and pins the validated address at connection time, rejects non-public addresses, disables redirects, and does not forward push credentials through a proxy. Restrict egress further at the host firewall as appropriate. Browser subscriptions and VAPID keys use the primary SQLite database; protect it and its backups. Native token encryption is documented in [native transports](native-notification-transports.md).

## Queue, delivery and receipts

Trusted servers can queue a push with `POST /api/novabase/push/send` and a superuser token, or call `push.Send(app, input, idempotencyKey)` from trusted Go code. Never put a superuser token in app code. The request takes the exact auth collection and record ID:

```json
{
  "collection": "users",
  "recipient": "APP_AUTH_RECORD_ID",
  "title": "Your order is ready",
  "body": "Pick it up at the front desk.",
  "url": "/orders/19",
  "tag": "order-19",
  "ttl": 86400,
  "urgency": "high",
  "topic": "order-19",
  "data": {"order": 19}
}
```

- Omit `ttl` for one day. Explicit `0` means immediate transport attempt only: NovaBase gives it a short dispatch window, never retries or resumes it after restart, and asks each transport not to store it. Positive TTL up to 2,419,200 seconds counts from enqueue time, not from the last retry. In Go use `TTL: &ttlSeconds` to set it explicitly, or `nil` for the default.
- `urgency` is `very-low`, `low`, `normal` or `high`. `topic` accepts 1–32 letters, digits, underscores or hyphens. It is a transport collapse hint, not an idempotency key. Provider behavior varies. Keep the message JSON under 3,600 bytes and do not send sensitive details to a lock screen.
- Passing `Idempotency-Key` commits one job and at most one delivery per installation snapshot, even if two requests race. Same key and canonical content returns the job and current outcomes (`200`, `replayed: true`); changed content returns `409`. New requests return `201` when **queued**, with an `id`, `pending`, `accepted`, `unknown`, `expired`, `gone`, `failed`, and `deliveries`. The old `delivered` label is replaced by `accepted`. A job with zero installations is still idempotent. Legacy v1 send keys already recorded for a recipient are rejected rather than risk a new send. Replay safely only within the recorded retention window.
- Workers use SQLite leases and attempt numbers; requests happen outside SQLite transactions. Delivery retries respect the deadline, retry cap, provider response and `Retry-After`. A process crash after remote acceptance but before recording the response can cause another provider request. Exact-once provider display is not guaranteed; apps should deduplicate the stable `deliveryId` and reload the inbox on reconnect.
- `accepted` means the transport acknowledged it. `unknown` means an attempt may have reached the transport but acceptance could not be proved. `gone`, `failed` and `expired` are terminal. `pending`, `sending` and `retry` are active. No HTTP status proves the phone displayed a message.
- App users can opt in and `POST /api/novabase/push/receipts`: `{ "deliveryId": "...", "deviceId": "...", "event": "received" }` or `"opened"`. Only the current recipient who owns that registration can report a receipt. Browser callbacks report from a signed-in window; a user may open or read the inbox independently. Receipts are app observations, not provider delivery metrics. Do not report display when you cannot observe it.

Superuser read APIs:

- `GET /api/novabase/push/jobs/{id}` for per-installation results and status totals.
- `GET /api/novabase/push/deliveries?status=&recipient=&cursor=&limit=` for recent deliveries.
- `GET /api/novabase/push/deliveries/{id}/attempts` for individual attempts without endpoint or token details.
- `GET /api/novabase/push/metrics` for the last day's queue, attempts and reported receipt counts per transport/state.
- `POST /api/novabase/push/test` with `{"subscription":"ID"}` is a direct smoke test against a real browser subscription; use a consenting test installation only. The endpoint refuses if dispatch is paused.

A `404` or `410` retires a dead Web Push endpoint. NovaBase does not mistake general provider errors for dead native tokens. Subscriptions expire hourly and the individual app user's removal deletes their installation and delivery data. Completed payloads are cleared; new job, delivery and idempotency history is retained until 30 days after the dispatch deadline. Upper bound per recipient: 100 browser/UnifiedPush registrations, plus 100 native registrations. Provision and measure before operating at scale; there is no device-level SLA.

## Inbox and backup safety

With the push plugin registered, [app inbox](app-inbox.md) publication writes the inbox record and push intent in the **same** transaction (unless its data says `"push": false`). By default only a generic prompt and stable `noticeId` leave NovaBase. `"pushPreview": true` opts into title/body preview, not a copy of inbox metadata. Full private content is fetched from the authenticated inbox.

Use `NB_PUSH_PAUSED=1` for staging, cloned data, manual restores, or when you need to stop all delivery without stopping the app. NovaBase's built-in restore automatically writes a private `.novabase-push-restore-paused` file into the data directory. Before removing it, review recipient ownership, installed tokens, queued work and the provider environment. The marker is not copied into normal backups. **For manual database copies, set the pause yourself before starting the copy.** Rotate/configure provider keys through the host's secret store, never through a source repository. No live service or device is needed for the local protocol fixtures.

For the Studio composer and app manifests, see [NovaBase Messaging](messaging-console.md).
