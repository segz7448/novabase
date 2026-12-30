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

This single-record workflow edits existing records only. It merges edits to
different fields (see [Automatic merge](#automatic-merge)). It does not detect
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
| POST | `/api/novabase/sync/{collection}/slice` | Submit `{"field":"region", "equals":"west", "cursor":""}` for one slice. |
| PATCH | `/api/novabase/sync/{collection}/{record}` | Submit `{"revision":"...", "changes":{...}, "baseValues":{...}}`. `baseValues` is optional. HTTP 409 includes current permitted values. |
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
background sync when the app is closed.

## Automatic merge

The bundled browser, Dart and Python clients remember the value each edited
field had when the edit was queued, and send it as `baseValues`. If the record
changed in the meantime, the server applies the edit when every edited field
still holds its base value, or already holds the proposed value. Edits to
different fields from two devices are both kept. If any edited field changed to
something else, the whole edit is a conflict: nothing is applied and you decide.

Merged edits go through the same rules, validation and hooks as any update. A
rule that depends on several fields is evaluated against the merged record.
Deletes never merge. Requests without `baseValues`, including those from older
clients, keep the strict revision check. In change sets, `baseValues` is allowed
on update operations only and must name exactly the edited fields.

## Download a slice

A slice caches only the records where one configured field equals one value.
The field must be in the sync allowlist, visible, not encrypted, and a text,
single select, number or bool field. Current list and view rules still apply to
every page, so a slice never widens access. Pages hold up to 50 records.

```js
const west = new OfflineCollection({
    collection: 'notes', slice: {field: 'region', equals: 'west'},
    authCollectionId, accountId, getToken,
});
await west.sync();
```

Dart takes `slice: (field: 'region', equals: 'west')`. In Python, pass
`slice_selector={'field': 'region', 'equals': 'west'}` and call
`refresh_slice()`. Each slice has its own cache. A record that stops matching
leaves that cache on the next sync; queued edits are still sent.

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

## One online/offline watch

Call `watch` on an opted-in collection to receive cached rows immediately, local
pending edits as soon as they are stored, and confirmed rows after reconciliation.
Conflicts include the proposal and the permitted current values when available.
Pending deletions are omitted from `items` but remain visible in `changes`.
The app must still cache its own shell if it wants to reopen completely offline.

```js
const stop = notes.watch(client, ({items, changes, source}) => render(items, changes, source));
// Cached while offline; after reconnect: confirmed or conflict.
await notes.update(recordId, {title: 'Revised at the site'});
// When the app leaves the view:
await stop();
```

The native Dart client's `watch(authChanges: sessionChanges)` yields the same
statuses via a Dart stream. Pass an auth-change stream to clear the watch
immediately on sign-out or account switch. Both clients refresh on realtime
invalidations and periodically recover from missed events while running.
No background sync is promised after the app closes. Keep the caches private;
call `purge()` when signing out of an untrusted or shared device.

## Atomic change sets

For a set of 1–25 record operations that must succeed or fail together, use
`POST /api/novabase/sync/change-sets` with a client-generated, stable request `id`
and `operations`. Each operation names its `collection`, `id`, and `kind`.
Use `values` for create/update and the opaque base `revision` for update/delete.
Every operation is authorized and validated by the server; cross-collection
sets work only across opted-in collections. A stale revision is a 409
`revision_conflict` with a zero-based `operation` index; pull that record under
its current rules for review. A denied or invalid operation also rolls back
the whole set.

The same request ID plus the same body can be retried after a dropped response
or server restart. The acknowledgment carries `committed` and `replayed`; it
contains no record contents. Reusing the ID with different content returns
409 `id_reused`. Never replace a request ID when the first attempt's outcome
is unknown. NovaBase keeps a compact receipt in SQLite for each committed ID;
restoring a database backup also restores its receipts as of that backup.

```js
await notes.queueChangeSet([
    {kind: 'update', id: note.id, revision: note.revision, values: {title: 'Transfer recorded'}},
    {kind: 'create', collection: 'receipts', values: {owner: userId, title: 'Transfer receipt'}},
]);
// Sync, or let a running watch sync after reconnect. A group conflict stays
// pending for explicit review and can be discarded when the result is known.
```

`queueChangeSet` (browser and native Dart) stores the group under the instance
that queued it. Use one coordinator for related collections and avoid separately
queuing edits to the same rows elsewhere. Its optimistic overlay includes the
rows in that instance's collection; other collections refresh from the server
after commit. For persisted work from older clients, the legacy individual
routes and their existing conflict behavior still work.
