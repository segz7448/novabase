# Anonymous auth

Set `NOVABASE_ANONYMOUS_COLLECTION=users` on the NovaBase server and restart to allow guest sign-in for one application auth collection. The feature is off by default. The target collection must allow password sign-in, have MFA disabled, and accept a record populated with its field defaults. The normal collection auth rule still applies. Configure the server's mail delivery to support verified upgrades.

A guest is a real authenticated record with a reserved placeholder email and a random internal password. For access to private application data, write ownership rules using `@request.auth.id`, as for other authenticated records. Use `@request.auth.verified` for access reserved for verified accounts; authentication alone does not imply a verified email. The guest ID is preserved during upgrade. Guest creation and upgrade attempts are rate-limited; guest accounts persist until deleted. Back up and manage them like other auth records.

```js
import { novaBaseAnonymousAuth } from '/_/novabase/anonymous-auth.mjs';
const guests = novaBaseAnonymousAuth(pb);
await guests.signIn();
await guests.requestUpgrade('you@example.com');
await guests.confirmUpgrade(codeFromEmail, chosenPassword);
```

The confirmation code expires in 10 minutes and is tied to the current guest record. Confirmation verifies the email, installs the chosen password, and invalidates the old guest token. An existing account with that email is never merged or overwritten. A lost guest credential cannot be recovered until the user upgrades.

API: `POST /api/anonymous-auth/sign-in`; authenticated `GET /api/anonymous-auth/status`, `POST /api/anonymous-auth/upgrade/request` with `{email}`, and `POST /api/anonymous-auth/upgrade/confirm` with `{code,password}`. Studio → Access → Anonymous auth shows the active configuration without changing it.
