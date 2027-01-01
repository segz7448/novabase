# Generate an app-specific TypeScript SDK

Export collection definitions from NovaBase Studio and generate a module:

```sh
novabase sdk-ts collections.json > novabase.generated.ts
```

Alternatively use **Studio → API reference → Generate TypeScript SDK** to
preview and download the module for the current schema, without exporting it
first. The downloadable equivalent is a superuser-only endpoint at
`GET /api/novabase/sdk/typescript`. The source contains schema-derived type
names and enum values, not data, tokens, rules or credential settings.

```ts
import { novaBaseClient, type Row } from './novabase.generated';

const db = novaBaseClient('https://your-novabase.example', {
  token: () => pb.authStore.token,
});
const items: Row<'orders'>[] = (await db.list('orders', { perPage: 25 })).items;
const order = await db.create('orders', { price: 32.5, status: 'new' });
await db.update('orders', order.id, { status: 'sent' });
```

The module needs TypeScript 5.4+ and Fetch (modern browsers/Node). It does not
store tokens, follow redirects, or grant new access. Auth flows remain in the
existing JS or Dart SDK. Record outputs omit hidden/password/token fields and
write inputs omit system, autodate and file fields. Relations contain record
IDs; file fields contain file names. `Json` permits JSON values and select
fields map to string unions. `NoInfer` ties create and update types to the
chosen collection instead of letting the data argument widen the collection.

Views are read-only. Auth collections are read-only in this client; use the
existing auth API to manage accounts. When a base collection requires a
hidden or file field, this JSON client does not offer create/update for that
collection. Use the standard forms/multipart API. The current server's access
rules still decide whether a method is permitted. Types describe the schema,
not policy results; client-side type-checking is not a runtime validator.
Regenerate after schema changes and run your normal TypeScript compiler in CI.

## Retry an update when a record changes

```ts
const updated = await db.updateWithRetry('orders', order.id, current => ({
  price: current.price + 1,
}), { maxAttempts: 8 });
```

The client reads the latest record and sends a conditional PATCH with its
[record version](record-versions.md). On HTTP 412 it waits briefly, reads again,
and runs your callback against that result. Keep the callback free of side
effects: it can run more than once. The default is six total attempts; set
`maxAttempts` from 1 to 16 or pass an `AbortSignal` to stop waiting and retrying.
The final conflict is a `NovaBaseSDKError` with status 412. The client never
retries a server error, an authorization error, a callback error, a network
failure or a missing version. A canceled or failed network request may already
have committed; check the record before retrying it yourself. This method needs
both record view and update access. Ordinary `update` is unchanged.
