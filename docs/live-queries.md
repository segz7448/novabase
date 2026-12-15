# Live queries

Subscribe to a filtered list and it stays current by itself: NovaBase pushes events over the existing realtime SSE connection as matching records change. This is Firestore's `onSnapshot` (and Parse LiveQuery) over the same connection PocketBase realtime already uses.

Topic form: `novabase-live/{collection}?filter=<urlencoded>`. The collection's list rule is evaluated for the subscribing user on every event, so a client never sees a record it could not list. Guests cannot subscribe; superusers see everything.

Events:

- `create`: a new record matches the filter.
- `update`: a matching record changed, or a record changed INTO the filter (upsert it).
- `delete`: a record was deleted or changed OUT of the filter (remove it; removal is idempotent).

Create and update carry the visible record fields. Delete carries only `{"action":"delete","record":{"id":"..."}}` on the subscription topic, and is sent only if the row matched before the change.

## Client

The module at `/_/novabase/livequery.mjs` fetches the initial list and maintains it:

```js
import { novaBaseLiveQuery } from '/_/novabase/livequery.mjs';
const live = novaBaseLiveQuery(pb);
const stop = await live.subscribeList('orders', "status='pending'", (items) => {
  renderOrders(items);
});
// later: await stop();
```

After a reconnect the module refetches the list and re-emits, so transient gaps heal. Events are delivered with a short blocking handoff per client (a live SSE connection always has a reader), so a wedged client can at most delay a write by 250ms before its event is dropped.

## Studio

**Studio > Operate > Live queries** subscribes to any collection and filter and shows the matching records and the event stream, handy for proving a filter behaves as expected.
