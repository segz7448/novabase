# NovaWorkers, Stateful Rooms, and Worker Rollouts

These features run in the NovaBase binary using its local SQLite database. They don't require an external provider, proxy, or paid account. They're separate from the existing NovaFunctions and its trusted server-side helpers.

## Run a worker

1. Set `NOVABASE_WORKERS=1` in the server environment and restart to enable invocation. Studio and the administrator API are available without enabling execution.
2. In **Studio → Extend → NovaWorkers**, create a worker (for example, `checkout`). New workers start disabled. Add permitted route methods and paths, plus only the resource bindings that the code needs.
3. Publish a JavaScript release. Publishing validates syntax and saves a frozen version with a SHA-256 digest. It doesn't activate the code or grant it access to resources.
4. Choose a stable release in **Worker rollouts**, then enable the worker's request access. An authenticated worker accepts ordinary accounts from one named NovaBase auth collection (use its ID). Choose `public` only when these worker routes are meant to be callable without a login.

A custom `GET /checkout` route in worker `store` runs at `/api/novabase/worker-run/store/checkout`; `/` runs at `/api/novabase/worker-run/store`. Routes do not replace Studio, existing NovaBase APIs, or arbitrary site-root paths. Paths are exact or end in `/*`. A `GET` route also accepts `HEAD`. `GET`, `HEAD` and `OPTIONS` cannot change storage, SQLite keys or queues. The usual server API-key and IP firewall settings apply.

```js
exports.fetch = (request, env) => {
    const checkout = env.DB.get("checkout") ?? {count: 0};
    return {status: 200, body: {path: request.path, checkout}};
};
```

`request` has `method`, `path`, `query` (values are arrays), UTF-8 `body` (parsed for JSON content types), `contentType`, and `auth` (ordinary account `{collectionId,id}` or `null`). Worker code does not get raw authorization headers, cookies, host app objects or credentials. `fetch` returns `{status,body}`. The body is JSON, never HTML or browser-executable code. NovaBase sets `no-store`, rejects responses outside the limits, and includes `X-Nova-Worker-Version` on completed HTTP invocations. Returned application statuses do not by themselves abort writes; throw an exception to abort an invocation. A binding fault aborts all changes even if caught by JavaScript.

### Capabilities

Configure a list of bindings, for example:

```json
[
  {"name":"DB","kind":"sqlite"},
  {"name":"Files","kind":"storage"},
  {"name":"Jobs","kind":"queue","queueId":"YOUR_PULL_QUEUE_RECORD_ID"}
]
```

| Type | Methods | Scope |
| --- | --- | --- |
| `sqlite` | `get(key)`, `put(key, jsonValue)`, `delete(key)` | A SQLite-backed JSON key space for this worker and alias only, not arbitrary SQL or access to application tables. |
| `storage` | `get(key)`, `put(key, canonicalBase64)`, `delete(key)` | A small-object store backed by SQLite, for this worker and alias only. No server paths or other buckets. |
| `queue` | `enqueue(jsonValue)` → job ID | One named binding to an existing NovaBase pull queue record ID. Cannot read, ack or enqueue to other queues, and cannot send to a function/webhook queue. Create a dedicated pull queue for each worker unless deliberate sharing is wanted. |

`get` returns `undefined` for absent keys; `delete` returns whether a key existed. An alias renamed or removed no longer exposes its keys; adding the same alias and kind to the same worker again restores access. Mutations to bindings are atomic with each invocation. Room writes and queue enqueues in a room command commit together. A GET whose handler throws can't write a binding. The SQLite, storage and queue scopes are not grants to code outside the worker. Do not put secrets in JavaScript source, and do not publish code from an untrusted author. Each call gets a fresh in-process JavaScript realm with a stack limit and a 250 ms execution deadline. The realm has no host filesystem, network requests, module loader or environment access. It is not an OS sandbox or a per-worker hard memory quota. Deploy untrusted code on a separate server or process with its own OS limits rather than publishing it here.

## Stateful Rooms

Choose **Private per signed-in user** to keep each user's room keys separate. **Shared within the auth collection** uses one state for a given room ID across eligible accounts; the application must enforce any narrower room membership or role rules before allowing reads or writes. Rooms cannot be opened to guests. Configure the same authenticated collection on the worker and use ordinary auth tokens, not superuser tokens, to call rooms.

```js
exports.room = ({auth, command}, env, state) => {
    const claim = state ?? {owner: null};
    if (command === "claim" && claim.owner === null) claim.owner = auth.id;
    return {state: claim, result: {claimedByMe: claim.owner === auth.id}};
};
```

Send `POST /api/novabase/worker-rooms/{worker}/{room}/commands` with a unique id from your application and a JSON command, for example:

```json
{"id":"claim-aster-94", "expectedRevision":0, "command":"claim"}
```

A new room starts at revision 0 with `state: null`. The handler receives `{room, revision, command, auth}`, its bindings, and the prior state. It must return `{state,result}`. The new state, result, next revision, and any binding writes commit in one SQLite transaction, so overlapping writes don't overwrite one another. `expectedRevision` is optional. A stale revision returns 409. The most recent 16 commands in a room retain replay results, keyed by account and ID. Repeating the same surviving command returns its saved response; reusing an ID for a different request returns 409. Once the replay record ages out by count (or an admin deletes a room), use an expected revision or your own durable operation ID if retries must remain safe. This is a bounded replay window, not permanent exactly-once delivery. Studio can inspect a saved room's state and delete it using its current revision. A subsequent command can recreate a deleted room.

## Worker Rollouts

Publish a release, then select a stable version and optionally a different canary version at 1 to 99 percent. Eligible traffic is assigned deterministically per worker and auth account, or by an optional opaque `X-Nova-Client` identifier or the immediate peer IP for anonymous calls. Use the same opaque ID across anonymous requests for a stable cohort behind a shared proxy; it is never proof of identity. Room commands use their room scope and ID as the cohort, so two users of the same shared room use the same release at a given deployment. Traffic counts measure handler invocations on the running server and reset at restart; an idempotent room replay doesn't execute the handler again.

Deploying a new split or rolling back uses the current worker revision to prevent overwriting another administrator's update. Promote a canary by selecting it as stable with no canary. Rollback restores a previously recorded stable release to 100% of new traffic, without reverting shared configuration, messages in queues or stored data. Keep state and binding migrations compatible with both releases before mixing versions. Existing requests can finish on the version they already chose.

## Administrator API and limits

All routes below require a superuser token. The base path is `/api/novabase/workers`.

| Method and suffix | Purpose |
| --- | --- |
| `GET` (base path) | List workers and server execution status. |
| `PUT /{worker}` | Save `{revision, config}`; revision 0 creates a new worker. |
| `GET /{worker}` | Read config, release headers, rollout history, and per-version counters. |
| `POST /{worker}/releases` | Publish `{source,label}`; label is optional. |
| `GET /{worker}/releases/{version}` | View immutable code and digest. |
| `POST /{worker}/deploy` | Update `{revision, primary, canary, percent}`; omit canary and percent for a single version. |
| `POST /{worker}/rollback` | Restore the stable release from `{revision, deploymentRevision}`. |
| `GET /{worker}/rooms` | List saved room keys, namespaces and revisions. |
| `GET /{worker}/rooms/{room}?scope=...` | Inspect a saved room's state. |
| `DELETE /{worker}/rooms/{room}?scope=...&revision=...` | Delete room state and its saved command replies. |

Current limits: 128 workers and 256 releases per worker; 32 route rules and 12 bindings per worker; 128 KiB each for JavaScript source and request and response bodies; 16 simultaneous invocations per process; 32 binding operations and 512 KiB of binding I/O per invocation. JSON binding values are limited to 16 KiB, with 1,024 keys and 4 MiB per worker. Objects are limited to 64 KiB each, with 1,024 keys and 16 MiB of stored base64 per worker. A pull queue binding stops accepting writes at 1,000 pending or running jobs. Each worker can store up to 256 rooms in total, including up to 64 per shared auth collection or 32 private rooms per account. A room can save 24 KiB of state and return up to 16 KiB per command. These features assume normal single-writer NovaBase operation, not a replicated or multi-region room service.

## Local checks

```sh
go test -race ./plugins/novaworkers
npm --prefix ui ci
npm --prefix ui run build
go build -o /tmp/novabase ./examples/base
node ui/tests/novaworkers-smoke.mjs /tmp/novabase
```

The browser smoke test uses an installed Chrome and an isolated local database. It creates a worker through Studio, publishes two releases, sets a 5% canary, commits and replays a room command, kills/restarts NovaBase, verifies persisted state, then rolls back and deletes the test room. Neither the build nor the test contacts a hosted worker service.
