# Presence authorization

The legacy global roster (`GET /api/novabase/presence`, realtime topic `novabase/presence`) is superuser-only. Existing non-admin clients should migrate to a named room rather than subscribing to the global topic. Clients cannot subscribe as guests.

Create a record in the `_nb_presence_rooms` system collection as a superuser. Set `name` and `access_rule` using the usual collection filter syntax. For example, use `@request.auth.id = "USER_RECORD_ID"` for one account, or `@request.auth.role = "staff"` if `role` is a trusted, server-managed field on your authentication records. `@request.auth.id != ""` explicitly allows signed-in users. A blank or invalid rule denies regular users. Superusers can inspect any configured room. The rule runs with realtime context and `GET`, without client headers, query, or body, for both roster reads and SSE. A single rule gates viewing and joining: anyone you allow can see the roster and be visible to other members.

Subscribe on the authenticated realtime client to `novabase/presence/ROOM` to join and get `join` and `leave` events. Fetch the current roster with `GET /api/novabase/presence/ROOM`. Reading the roster does not join the room. Multiple live subscriptions from the same account count as one user. Payloads do not use email addresses as display names and omit fields marked hidden. If using `name` or `username` for private data, mark it hidden or do not grant room access to other parties.

Rosters are process-local and backed by live SSE connections, not a database history. Reconnect and fetch a fresh roster after interruption. A changed room rule is checked on subscription, roster reads, and event delivery. Membership rules that depend on separate application records are checked on reads and delivery; the next subscription or disconnect also reconciles join/leave changes.

## Last-seen and disconnect cleanup

Set the signed-in user's preference with `PUT /api/novabase/presence/last-seen`
and `{"enabled":true}`. It is off by default; disabling deletes the account's
recorded times. Members can query `GET /api/novabase/presence/{room}/last-seen/{collection}/{record}`
only when both they and that account currently have access to the room. The
server records the last connection's departure. After an abrupt process exit,
the previous server checkpoint is used rather than claiming an exact failure
time. Timestamps age out after 30 days.

`PUT /api/novabase/presence/{room}/leases` takes a subscribed `clientId`, `kind`
(`typing` or `lock`), and `resource`. A resource lock is exclusive to one
connection; typing can be shared. A lease expires in 30 seconds if not renewed,
which bounds stale state after an unreachable client stops renewing. Explicit
release uses the same request plus `release: true`. A restart clears all leases.
Read currently visible leases at `GET /api/novabase/presence/{room}/leases/{kind}/{resource}`.
The browser `@novabase/client/presence` helper's `hold()` renews on its original
connection and exposes explicit release and `onLost`. Leases are advisory app
coordination, not a replacement for transaction or record authorization rules.
