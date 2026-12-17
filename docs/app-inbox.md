# App inbox

NovaBase provides a durable in-app notification inbox using the primary SQLite database and existing realtime connection. It does not send email or SMS. With the push plugin enabled, publication also queues a generic alert for registered devices in the same transaction; set `"push": false` in `data` to keep it inbox-only. See [push delivery and privacy](web-push.md). Each inbox belongs to one authenticated app record, keyed by auth collection ID and record ID. Guests and superusers cannot read app inboxes via the recipient API; the superuser publishing API sends to an exact app user rather than impersonating them.

Open **Studio > Access > App inbox** to publish a notification. Trusted Go integrations can use `inbox.Publish(app, input, idempotencyKey)`. From another server, use `POST /api/novabase/inbox/publish` with a superuser token and the body below. Never put the publisher token in app code.

```json
{
  "collection": "users",
  "recipient": "APP_AUTH_RECORD_ID",
  "kind": "order.ready",
  "title": "Your order is ready",
  "body": "Pick it up at the front desk.",
  "data": {"order": 19}
}
```

An optional `Idempotency-Key` of up to 80 letters, digits, dots, underscores, colons or hyphens makes retries safe for that recipient. Replaying the same notice returns the same ID. A change to the content with the same key returns HTTP 409. Notices stay in SQLite across restart and are removed when the recipient record is individually deleted. If you delete an entire auth collection, remove old inbox rows according to your retention policy before ever restoring that collection ID; data is not exposed to other collection IDs. No automatic expiry is configured.

Authenticated app clients can:

- `GET /api/novabase/inbox?limit=20&unread=1` to get `items`, the total `unreadCount`, and `nextCursor`. Leave out `unread=1` to include read notices. Pass `cursor=NEXT_CURSOR` for the next page. Limits are 1–100; default 20.
- `PATCH /api/novabase/inbox/{id}` with `{"read":true}` or `{"read":false}` to change read state idempotently.
- `POST /api/novabase/inbox/read-all` to mark every unread notice for the current caller in one SQLite write.
- Subscribe to the `novabase-inbox` realtime topic for an authenticated, recipient-scoped `{"changed":true}` invalidation. Reload the durable list after connecting, reconnecting, and receiving a change. Invalidations do not carry the notification itself and are best-effort: they can be dropped if the SSE client is busy or offline.

The browser module served by NovaBase at `/_/novabase/inbox.mjs` wraps these calls for a JavaScript SDK client that is already authenticated:

```js
import { novaBaseInbox } from '/_/novabase/inbox.mjs';
const inbox = novaBaseInbox(pb);
const stop = await inbox.subscribe(() => { void inbox.list().then(renderInbox); });
// Later: await stop(); then clear the app's session state.
```

Keep the notification body focused on what the recipient needs. It is stored in the primary app database and included in that database's backups.
