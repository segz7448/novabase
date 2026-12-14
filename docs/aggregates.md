# Collection aggregates

Aggregates are off by default. Set `NOVABASE_AGGREGATES=invoice_totals.amount,invoice_totals.quantity` before starting NovaBase. The list allows at most 128 pairs. Each listed collection enables count; each listed visible, non-system numeric field additionally enables sum, average, minimum, and maximum. Use `collection.*` to opt a collection into count without any numeric fields. Base collections only; auth, view, and system collections are excluded. Remove the entry and restart to disable it. For a collection rename, update the configuration before restarting.

```http
GET /api/novabase/aggregates/invoice_totals?metrics=amount,quantity&filter=status%20%3D%20%27open%27
Authorization: YOUR_APP_AUTH_TOKEN
```

```json
{
  "count": 2,
  "fields": {
    "amount": {"sum": 20.5, "avg": 10.25, "min": 10.25, "max": 10.25},
    "quantity": {"sum": 7, "avg": 3.5, "min": 2, "max": 5}
  }
}
```

Omit `metrics` for count only. Up to eight numeric fields can be requested and an optional filter may use up to 32 comparisons on direct visible scalar fields. Related, hidden, generated, and request-context filter operands are not supported. With no matches, count and sum are zero and average/min/max are null. SQLite uses double precision for numeric results; this is not a decimal ledger. If exact decimals matter, use an appropriate integer unit and stay within the exact integer precision of your clients.

The authenticated caller's current collection list rule is evaluated in SQLite together with the filter, using the same rule resolver as the record list, without exposing records. A locked list rule denies non-superusers. Records duplicated by joins count once. No result is cached. The route shares collection-list rate limits and has a three-second database deadline. Configure an appropriate list rate limit before exposing an expensive scan. It does not execute custom record-list or enrich hooks: if those hooks impose additional access restrictions, express those restrictions in the collection list rule before opting in. Like listing records, an unlocked public rule permits public counts on explicitly enabled collections.

In Studio, open **API reference → Aggregates** for the collection. The interactive preview runs with your Studio superuser privileges; it is not a preview of someone else's permissions. Test app callers with their own auth token.
