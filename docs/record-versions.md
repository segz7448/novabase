# Record versions (optimistic concurrency)

Two people editing the same record should not silently overwrite each other. Record versions let a client say "apply this only if nobody changed the record since I read it". It is opt in per request.

## Use it

Add `?etag=1` when reading one record to get its version in the `ETag` header. Reads without it are unchanged and pay nothing.

```
GET /api/collections/counters/records/RECORD_ID?etag=1
ETag: "3f0c1a..."
```

Send it back with the write:

```
PATCH /api/collections/counters/records/RECORD_ID
If-Match: "3f0c1a..."
```

| Result | Meaning |
|---|---|
| 200 (or 204 for delete) | The record was unchanged, the write is applied. An update returns the new `ETag`. |
| 412 | The record changed or is gone. Nothing was written. Read it again and retry. |

Without `If-Match` the request behaves as before (last write wins). `If-Match: *` only requires that the record still exists.

## Retry with the generated TypeScript SDK

Use [`updateWithRetry`](typed-sdk.md#retry-an-update-when-a-record-changes) to reread and recompute the update on HTTP 412. It never replays an ambiguous network failure.

## Retry loop (JavaScript)

```js
async function increment(url, headers = {}) {
  for (let attempt = 0; attempt < 10; attempt++) {
    const read = await fetch(`${url}?etag=1`, { headers })
    if (!read.ok) throw new Error(`read ${read.status}`)
    const record = await read.json()
    const write = await fetch(url, {
      method: "PATCH",
      headers: { ...headers, "Content-Type": "application/json", "If-Match": read.headers.get("ETag") },
      body: JSON.stringify({ n: record.n + 1 }),
    })
    if (write.ok) return write.json()
    if (write.status !== 412) throw new Error(`write ${write.status}`)
    await new Promise((r) => setTimeout(r, Math.random() * 20 * (attempt + 1)))
  }
  throw new Error("still conflicting after 10 attempts")
}
```

## Several records at once

Put `If-Match` in the `headers` of each request of a [batch](conditional-batches.md). The batch is one transaction: if any version is stale, nothing is written. The batch answers 400 and the failing request reports 412.

## Scope

- The version covers the stored columns of that record, hidden fields included. It does not cover expanded relations.
- Versions change if the superuser auth token secret is rotated. Clients then get one 412 and read again.
- This detects conflicting writers. It does not make writes run in parallel: SQLite still commits one write at a time.
