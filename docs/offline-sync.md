# Offline edits with SQLite

Set `NOVABASE_OFFLINE_SYNC=notes:content,title` when starting the server to
allow one base collection and an explicit set of simple, non-hidden fields.
Choose fields that registered users can edit through your usual record rules.
This does not grant access, sync ownership fields automatically, or bypass your
view/update policy. File, relation, JSON and auth fields are excluded. The
collection's configured view and update rate limits are shared with the
standard record endpoints.

Use ordinary list endpoints to discover records online. The sync endpoints work
with known record IDs, not an entire offline database:

- `GET /api/novabase/offline-sync/{record}` returns authorized values and an
  opaque revision.
- `PATCH /api/novabase/offline-sync/{record}` takes `revision` and `changes`.
  It checks the revision within the same transaction as the record write.
  A stale revision returns HTTP 409 with current permitted values. A deleted or
  no-longer-visible record returns 404 without disclosing its state.

The sync Python client can keep those snapshots and edits in a local SQLite
file. Use a separate, private cache per user on trusted devices:

```python
from novabase import NovaBase, OfflineStore

with NovaBase(base_url) as client:
    auth = client.auth_with_password("users", email, password)
    store = OfflineStore("user-notes.sqlite", client,
                         account=auth.record.id, collection="notes")
    try:
        store.refresh(record_id)  # online
        store.queue(record_id, {"content": "Edited away from the network"})
        results = store.flush()  # on reconnect
        # For conflict: use store.cached(record_id) to compare server values
        # with the queued change. Discard and queue a reviewed edit to rebase.
    finally:
        store.close()
```

This first version edits existing records only. It does not auto-merge, detect
raw SQLite writes, sync attachment bytes, or erase copies a device already made
while offline. A network failure leaves an edit queued. If the first attempt
actually committed but its response was lost, a retry may surface a conflict,
not apply the edit twice. Authorization failures clear that record's cached
server values and pending changes when the client reconnects and checks them.
Call `store.purge()` on sign-out, and secure or delete the SQLite file if it
contains sensitive data. No tokens are saved in the file.

## Multi-collection sync and browser client

Use `NOVABASE_OFFLINE_SYNC='notes:owner,title,content;tasks:owner,title,done'` to
opt in multiple base collections. The existing endpoints and Python SDK still
address the first collection, `notes` in this example.

| Method | Endpoint | Purpose |
| --- | --- | --- |
| GET | `/api/novabase/sync/{collection}?after={cursor}` | List 50 authorized snapshots. Start with no cursor; stop when `nextCursor` is empty. |
| GET | `/api/novabase/sync/{collection}/{record}` | Read a known record and its revision. |
| POST | `/api/novabase/sync/{collection}` | Submit `{"id":"15lowercasechars", "values":{...}}` with a random lowercase alphanumeric ID; success is HTTP 200. |
| PATCH | `/api/novabase/sync/{collection}/{record}` | Submit `{"revision":"...", "changes":{...}}`. HTTP 409 includes current permitted values. |
| DELETE | `/api/novabase/sync/{collection}/{record}` | Set `If-Match` to the base revision. Returns 204 or a 409 conflict snapshot. |

The list enforces both list and view rules and returns only configured visible
fields. Creates and deletes run through the standard CRUD rules and hooks. If
create succeeds but the caller cannot view the result, the response contains
its ID but no usable revision or values. A successful create is acknowledged on
exact replay for seven days, scoped to actor and ID. This does not overwrite a
row or resurrect it if it was subsequently deleted. Do not intentionally reuse
IDs. Lost update responses can yield a conflict instead of duplicate writes.

The server ships a dependency-free browser SDK at `/_/novabase/offline.mjs`:

```javascript
import { OfflineCollection } from '/_/novabase/offline.mjs';

const notes = new OfflineCollection({
    collection: 'notes',
    authCollectionId: client.authStore.record.collectionId,
    accountId: client.authStore.record.id,
    getToken: () => client.authStore.token,
});
await notes.sync();                     // Cache visible records online.
const id = await notes.create({owner: client.authStore.record.id, title: 'Offline draft'});
await notes.update(id, {title: 'Better draft'});
console.log(await notes.list());       // Also works while disconnected.
const result = await notes.sync();     // Flush and reconcile on reconnect.
await notes.purge();                   // Before clearing auth on sign-out.
```

Call `remove(id)` to queue a deletion. When `list()` reports a conflict,
inspect it and call `discard(id)` to accept the server version, or discard and
queue reviewed changes against that version. Applications own when to sync,
such as on reconnect or when the user presses a button. For offline reloads,
cache your own app shell and the SDK in your PWA; there is no service worker
installed by NovaBase. The module requires a secure context and Web Locks.

This is per-account device storage, not a backup or an access-control boundary
against the device's owner. It does not store tokens. Use only trusted devices;
sign-out must purge the cache. Permission removals take effect locally when the
client reconnects. Scanning across pages is not a point-in-time snapshot, so
concurrent changes can require another sync. The browser cache supports up to
10,000 records per collection. It does not sync attachments or relations, offer
background sync when the app is closed, or auto-merge competing edits.

### Native Flutter and Dart

Add `clients/dart` as a path dependency named `novabase_offline` to your app.
Use a database path in the app's private storage (for example, Flutter's
application support directory). Instantiate `OfflineCollection` with the same
server origin, account IDs and token callback as the web version. Each
collection has its own cache scope; each has `sync`, `list`, `create`,
`update`, `remove`, `discard`, `purge` and `close`. Keep cache access in one
Dart isolate, purge on sign-out, and close when finished. Use HTTPS except for
localhost tests. The Dart package targets native builds; use the JavaScript
module on web. The Dart real-server fixture runs on Linux; mobile packaging
uses the native SQLite package and should also be tested in the Android and
iOS apps that consume it.
