# Web push

NovaBase sends VAPID web push notifications (RFC 8292 signing, RFC 8291 message encryption with the aes128gcm content coding) straight from the single binary. There is no push vendor account: the browser's own push service (free, operated by the browser maker) is the transport, and NovaBase talks its exact wire protocol. Subscriptions, delivery attempts and dead-subscription cleanup live in the primary SQLite database and its backups. Works for installed PWAs and websites; on iOS the app must be added to the home screen.

Open **Studio > Access > Web push** to see the VAPID public key, send a notification, list subscriptions with a per-device **Test** button, and review recent deliveries.

## Keys

On first use NovaBase generates a P-256 VAPID key pair and stores it in `_nb_push_config`; the private key is never returned by any API. To supply your own identity set `NB_VAPID_PRIVATE_KEY` (base64url 32-byte scalar), optionally `NB_VAPID_PUBLIC_KEY` (checked against the private key), and `NB_VAPID_SUBJECT` (a `mailto:` or `https:` contact URI, default `mailto:novabase@localhost`). **Rotate keys** in Studio replaces the stored pair; existing subscriptions keep working because VAPID only signs send requests, but apps should reload so browsers resubscribe against the new public key.

## Subscribing an app

Serve your app from the same origin as NovaBase (the normal single-binary deployment). The binary serves a ready service worker at `/nb-push-sw.js` that shows each push as a notification, focuses or opens the target page on click, and asks open windows to re-register when the browser rotates a subscription. The module at `/_/novabase/push.mjs` wraps the flow for an authenticated JS SDK client:

```js
import { novaBasePush } from '/_/novabase/push.mjs';
const push = novaBasePush(pb);
if (push.supported()) {
  const { id, subscription } = await push.subscribe(); // asks permission once
  // later: await push.unsubscribe();
}
```

`subscribe()` is idempotent; call it on every app load so a rotated subscription repairs itself. Registration upserts by endpoint: if the browser signs into a different account on the same device, the endpoint rebinds to the current user.

Authenticated app users can also call the API directly:

- `POST /api/novabase/push/subscriptions` with the `PushSubscription.toJSON()` body (`endpoint`, `keys.p256dh`, `keys.auth`, optional `expirationTime`). Endpoints must be https (loopback http is allowed for local fixtures).
- `GET /api/novabase/push/subscriptions` lists the caller's own subscriptions; a superuser lists all, with `collection` and `recipient` filters.
- `DELETE /api/novabase/push/subscriptions/{id}` removes one subscription (owner or superuser); `DELETE /api/novabase/push/subscriptions?endpoint=...` removes the caller's own by endpoint.
- `GET /api/novabase/push/vapid-key` returns the public key; it is not secret.

## Sending

`POST /api/novabase/push/send` with a superuser token reaches every subscription of one app user:

```json
{
  "collection": "users",
  "recipient": "APP_AUTH_RECORD_ID",
  "title": "Your order is ready",
  "body": "Pick it up at the front desk.",
  "url": "/orders/19",
  "icon": "/icons/order.png",
  "tag": "order-19",
  "ttl": 86400,
  "urgency": "high",
  "topic": "order-19",
  "data": {"order": 19}
}
```

`ttl` is the seconds the push service holds an undeliverable notification (0-2419200, default 86400). `urgency` is `very-low`, `low`, `normal` or `high`. `topic` collapses: a pending push with the same topic is replaced. The encrypted payload is limited to 3800 bytes. An optional `Idempotency-Key` makes retries safe for that recipient: replaying the same content returns the recorded outcome with `"replayed": true` and no resend; changed content with the same key returns HTTP 409. The response is a summary: `subscriptions`, `delivered`, `gone`, `failed`, and a per-subscription `deliveries` array with status, HTTP status and attempts.

Every send is recorded in `_nb_push_deliveries` before the first network call, so a crash never hides an attempt. A throttled (429) or server-error (5xx, network) response is retried once. When the push service answers 404 or 410 the subscription is dead: NovaBase marks the delivery `gone` and deletes the subscription. Subscriptions past their browser-declared `expirationTime` are swept hourly. Deleting an app user removes their subscriptions and delivery history.

- `GET /api/novabase/push/deliveries?status=&recipient=&cursor=&limit=` lists the delivery log (superuser).
- `POST /api/novabase/push/test` with `{"subscription":"ID"}` sends a fixed test notification to one device.

## App inbox integration

Every durable [app inbox](app-inbox.md) notice also pushes to the recipient's devices, with the notice title, body, a `url` taken from the notice `data.url`, tag `inbox-<notice id>`, and the notice id as the send dedupe key. Set `"push": false` in a notice's `data` to keep it inbox-only.

## From Go

Trusted server code can call `push.Send(app, push.SendInput{...}, idempotencyKey)` directly. Hooks, workflows and NovaFunctions can use the HTTP API above with a superuser token, or the Go call.
