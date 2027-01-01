# Reactive queries

Save a SQL query once, subscribe to it, and receive its rows again whenever they
change. It can join tables and total them, which [live queries](live-queries.md)
on a single collection cannot.

Only a superuser can create or change queries. A superuser saves queries as records in `_nb_queries` (Studio > Operate >
Reactive queries):

| Field | Meaning |
| --- | --- |
| `name` | Lowercase letters, digits and underscores |
| `sql` | One `SELECT`, `WITH` or `VALUES` statement |
| `access` | `superuser` (default) or `signedIn` |

```js
const stop = await client.realtime.subscribe('novabase-query/my_totals', (data) => {
    if (data.error) return showUnavailable();
    render(data.rows);
});
```

## Access

**Collection API rules do not apply.** A `signedIn` query returns whatever its
SQL selects to any signed-in account, so restrict it in the SQL. `:auth_id` and
`:auth_collection` are filled by the server from the subscriber's login and
cannot be set by the client. The database does not separate accounts for you:
a `signedIn` query without such a condition shows the same rows to every
signed-in account, from every auth collection:

```sql
SELECT count(*) AS orders, sum(total) AS spent FROM orders WHERE owner = :auth_id
```

Guests cannot subscribe. The database is opened read-only for these queries.

## Behavior and limits

- The current rows arrive on subscribe, then only when they differ.
- Every commit to the main database counts, whether it came from the API, the
  SQL console, the CLI or another process.
- The server looks for commits every 100 ms (1 s in the quiet profile), and
  only while someone is subscribed. It waits longer when queries are slow, up to
  2 s. A client sees the latest rows, not every step in between.
- Any commit reruns every subscribed query. Subscribers with the same question
  share one run; a query using `:auth_` runs once per account. Index what your
  queries read, and watch the cost with many accounts on a busy database.
- Results are limited to 1,000 rows and 1 MB, queries to 2 seconds, and a client
  to 16 query subscriptions. Give every column its own name.
- Time based conditions are not rechecked until something is committed.
- One server process only.
- There is no switch to turn the feature off. It does nothing until a
  superuser saves a query and someone subscribes.
