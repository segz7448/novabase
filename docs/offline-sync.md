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
