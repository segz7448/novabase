# Live queries

Subscribe to a filtered list and it stays current by itself: NovaBase pushes events over the existing realtime SSE connection as matching records change. This is Firestore's `onSnapshot` (and Parse LiveQuery) over the same connection PocketBase realtime already uses.

Topic form: `novabase-live/{collection}?filter=<urlencoded>`. The collection's list rule is evaluated for the subscribing user on every event, so a client never sees a record it could not list. Guests cannot subscribe; superusers see everything.

Events:

- `create`: a new record matches the filter.
- `update`: a matching record changed, or a record changed INTO the filter (upsert it).
- `delete`: a record was deleted or changed OUT of the filter (remove it; removal is idempotent).

Create and update carry the visible record fields. Delete carries only `{"action":"delete","record":{"id":"..."}}` on the subscription topic, and is sent only if the row matched before the change.

## Client

The helper at `/_/novabase/livequery.mjs` listens first, then reads the
server-authorized first page. Realtime messages coalesce into a refresh, rather
than splicing individual events into the wrong rank. An `id` tie-breaker is
added when needed. Reconnect and periodic catch-up repair missed notifications.

```js
import { novaBaseLiveQuery } from '/_/novabase/livequery.mjs';
const stop = await novaBaseLiveQuery(client).subscribeList('orders', "status='pending'", (items, deltas) => {
  renderOrders(items);           // Always use the authoritative ordered items.
  renderChanges(deltas);        // add / change / move / remove with old/new indices.
}, { sort: '-created', limit: 20 });
// later: await stop();
```

Deltas describe the difference between consecutive first pages, not an exact
history of every write. Indices refer to the previous and current arrays, not
to a sequential patch order. A full snapshot contains at most 200 records.
Create a new watch after changing the account or token. Use the separate
[offline watch](offline-sync.md#one-onlineoffline-watch) for optimistic writes
and conflict state.

## Studio

**Studio > Operate > Live queries** subscribes to any collection and filter and shows the matching records and the event stream, handy for proving a filter behaves as expected.
