# Session management

NovaBase auth tokens are stateless JWTs. The sessions plugin adds a server-side session record on top of them: every successful login (any auth method) is recorded in a system `_sessions` collection and the issued token is re-minted with a `sid` claim pointing at that row. Token refreshes keep the same session, so a session means "one login, however often it refreshed".

The owner or a superuser can revoke a session. Revocation rejects its tokens on the next authenticated HTTP request and closes an associated realtime stream before it can deliver its next event. Tokens obtained through custom programmatic token issuance are not tracked unless the code uses the standard API auth response helper. Sessions also record the login IP, user agent, creation time and token expiry.

Tokens without a sid (issued before the feature was enabled, impersonate tokens, static API tokens) are not session-tracked and pass through.

## Endpoints

User-facing (any authenticated record, sees only its own sessions):

```
GET    /api/sessions          # the caller's sessions, newest first; the current one is marked
DELETE /api/sessions/{id}     # revoke one of the caller's sessions
```

Superuser:

```
GET    /api/sessions/admin             # all sessions, optional ?record=<id> filter
DELETE /api/sessions/admin/{id}        # revoke any session
```

A session item looks like:

```json
{"id": "...", "record": "<user id>", "collection": "users", "ip": "...", "agent": "...",
 "created": "...", "expires": "...", "revoked": false, "current": true}
```

## Client

The module at `/_/novabase/sessions.mjs` wraps the user endpoints:

```js
import { novaBaseSessions } from '/_/novabase/sessions.mjs';

const sessions = novaBaseSessions(pb);
const { items } = await sessions.list();
await sessions.revoke(items[0].id); // logs that session out on its next request
```

## Studio

Studio → Access → Sessions lists up to 200 recent sessions with record, collection, IP, agent, timestamps and state, filters by record id, and revokes any session with one click.
