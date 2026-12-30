# Live totals

Counts and sums that update as data changes and are pushed to subscribed
clients over the realtime connection.

Turn it on with the same allowlist as [aggregates](aggregates.md):
`NOVABASE_AGGREGATES=orders.amount,orders.quantity`. Empty means off.

```js
const stop = await client.realtime.subscribe(
    "novabase-totals/orders?metrics=amount&filter=" + encodeURIComponent("status = 'open'"),
    (totals) => render(totals),
);
```

Each message has the same shape as the aggregate endpoint:
`{"count":2,"fields":{"amount":{"sum":20.5,"avg":10.25,"min":10.25,"max":10.25}}}`.
The current value is sent right after subscribing, then only when it changes.
If access is lost (rule locked, collection removed) you get
`{"error":{"status":403,"message":"..."}}` and should clear the shown value.

## Access

Subscribers must be signed in. The collection list rule is applied to each
subscriber, with the same field and filter restrictions as the aggregate
endpoint. A client may hold at most 32 totals subscriptions.

## Behavior and limits

- Totals are recomputed after a commit, never inside the write. Bursts are
  merged, so a client sees the latest value and not every step in between.
- Subscribers asking the same question with the same access share one query.
  A list rule using `@request.` costs one query per user.
- With a rule other than locked or public, a write to any collection triggers a
  recheck, because the rule may read other collections.
- Each recomputation is a normal aggregate query and reads the matching rows.
  Index the columns used by your rule and filter. The pause between two passes
  is four times the last pass (100ms to 2s): at most ten updates a second, and
  large tables or many watchers update less often.
- Writes made with raw SQL or by another process, and time based filters, are
  picked up by a catch-up pass every 15 seconds.
- One server process only. Totals are not shared between instances.

**Studio:** API reference, then Aggregates, then **Watch live**.
