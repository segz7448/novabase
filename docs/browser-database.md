# Browser database

NovaBase serves a SQLite database that runs inside the browser. Use it to query
data kept on the device with ordinary SQL, including joins, totals and full-text
search, with or without a connection.

```javascript
import { LocalDatabase } from '/_/novabase/local-db.mjs';

const db = await LocalDatabase.open({ name: `notes-${accountId}` });
await notes.sync();                          // notes is an OfflineCollection
await db.mirror('notes', await notes.list()); // replace the local copy
const rows = await db.exec('SELECT title FROM notes WHERE stars > ?', [3]);
await db.batch([{ sql: 'CREATE TABLE IF NOT EXISTS pins(id TEXT PRIMARY KEY)' }]);
await db.destroy();                          // on sign-out
```

## What it does and does not do

- It is a local copy, not a replica. Changes made with SQL stay on the device.
  Send record changes through [OfflineCollection](offline-sync.md), then mirror
  again.
- `mirror` replaces one table in a single transaction. It refuses to overwrite a
  table you created yourself. Nested values are stored as JSON text and booleans
  as 0 or 1. It refreshes when you call it, not on its own.
- One tab can hold a stored database at a time. A second open fails; close the
  first, or share it through your own app.
- Storage uses the browser's private file system. The browser may remove it
  under disk pressure, and anyone with the device can read it. Do not treat it
  as a backup. Pass `memory: true` for a database that disappears on close.
- The page must be served from the same origin as NovaBase and over HTTPS or
  localhost. If your own server sets a Content-Security-Policy, the worker needs
  `script-src 'self' 'wasm-unsafe-eval'`.
- Queries run one at a time in a background worker. A very long query delays the
  ones after it.

The engine is the SQLite project's own WebAssembly build, downloaded by the
browser only when a page imports the module (about 1.6 MB before compression).
