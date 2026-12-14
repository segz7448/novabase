# Passkeys

Passkeys are opt-in for regular app accounts. Studio superusers do not
use this endpoint to enroll or log in. Set one exact browser origin and a
comma-separated list of application auth collections, then restart:

```sh
NOVABASE_PASSKEY_ORIGIN='https://app.example.test' \
NOVABASE_PASSKEY_COLLECTIONS='users' ./novabase serve
```

Use your real HTTPS origin with no trailing slash. Local development permits
`http://localhost:PORT` only. The origin must be where the app page runs; serve
it and reverse-proxy the NovaBase API on the same origin. The RP ID is the
origin's exact host. Moving to another domain generally requires reenrollment.
See **Studio → Auth settings → Passkeys** to check current configuration.

Use the embedded browser helper on a current browser that supports the
WebAuthn JSON methods. Keep your app's normal sign-in as a fallback:

```js
import { novaBasePasskeys } from '/_/novabase/passkeys.mjs';

const keys = novaBasePasskeys('users', () => pb.authStore.token);
// In a signed-in account settings page, after a deliberate click:
await keys.register(currentPassword, 'My laptop');
const { credentials } = await keys.list();
await keys.remove(credentials[0].id, currentPassword);
// On the sign-in page, after a deliberate click:
const result = await keys.login();
pb.authStore.save(result.token, result.record);
```

The examples show available actions; do not remove a credential immediately
after registration in a real app. Never persist the password or render rejected
assertion data into logs. The helper does not persist authentication tokens.

Enrollment and removal require a signed-in token and password confirmation.
Enrollment is restricted to password-enabled collections without MFA enabled;
existing passkeys still respect the normal MFA rule if MFA is enabled later.
This prevents enrolling new authentication factors using an old bearer token
and password while a second factor is required. For an enrolled key and an
MFA-enabled collection, a first-factor response can return HTTP 401 with
`PasskeyError.mfaId`; complete the distinct existing factor with that ID, or
pass the ID to `keys.login(mfaId)` if passkey is the second factor. Never treat
a returned MFA ID as an authenticated session. The standard AuthRule, hooks,
login alerts, token issuance and per-IP lockout continue to apply.

Credential private keys never leave the authenticator. NovaBase stores a
public key, opaque account handle and metadata in SQLite. Ceremonies require
user verification, cannot be used cross-origin, have short-lived single-use
challenges and are rate-limited. Revoking a passkey blocks later use of the
credential, but does not revoke standard auth tokens already issued. Do not
use synced passkeys as a substitute for session revocation or account recovery.

API paths are under `/api/novabase/passkeys/{collection}`: `POST /register/begin`
and `/register/finish`, `POST /login/begin` and `/login/finish`, `GET /credentials`,
and `DELETE /credentials/{id}`. Mutation requests require the configured Origin
header. Pass the JSON challenge session in the body, never in the URL. Use
SDK feature detection to keep a normal login path for older browsers.

Verification uses actual browser ceremonies against a loopback NovaBase
binary with Chromium's CTAP2 virtual authenticator, including bad origin,
missing user verification, expiry, replay, revocation, MFA and fallback. This
is not a physical-device compatibility certification.
