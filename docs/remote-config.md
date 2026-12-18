# Remote config and A/B experiments

Change app behavior without shipping a new app version, and test variants against each other with real metrics. Remote config serves versioned JSON values apps read at runtime; experiments assign visitors sticky variants and attribute metrics to them. This matches Firebase Remote Config + A/B Testing (and GrowthBook) inside the binary, at $0.

Open **Studio > Operate > Remote config**. Pairs with the feature flags already in NovaBase: flags switch features on and off with percentage rollouts; remote config carries whole JSON payloads, and experiments measure outcomes.

## Remote config

Apps read published values with no login (config is app-level, not secret):

`GET /api/novabase/rc/config/{name}` → `{"name":"checkout","value":{...},"version":3}`

Superusers manage configs:

- `PUT /api/novabase/rc/config/{name}` with `{"value": <any JSON up to 16 KB>}` creates or updates; every save bumps the version and archives the old one.
- `GET /api/novabase/rc/configs` lists all; `GET /api/novabase/rc/config/{name}/versions` lists the last 50 versions.
- `POST /api/novabase/rc/config/{name}/rollback` with `{"version":1}` restores an earlier value as a new version.

## Experiments

An experiment has 2-4 variants with unique keys, positive weights summing to 100, and an optional JSON payload per variant:

```json
[{"key":"control","weight":50,"payload":{"color":"blue"}},
 {"key":"test","weight":50,"payload":{"color":"red"}}]
```

- `PUT /api/novabase/rc/experiment/{name}` creates or edits variants (superuser). Editing weights mid-flight never moves an already-assigned visitor: assignments are recorded on first fetch.
- `PATCH /api/novabase/rc/experiment/{name}` with `{"status":"running"|"paused"|"done"}`. Only running experiments assign variants.
- `GET /api/novabase/rc/experiment/{name}/variant?distinctId=...` (no login) returns the visitor's sticky `variant` and its `payload`.
- `POST /api/novabase/rc/experiment/{name}/event` with `{"distinctId":"...","metric":"purchase"}` records a metric under the visitor's assigned variant.
- `GET /api/novabase/rc/experiment/{name}/results` (superuser) shows per-variant assigned visitors, metric counts, and distinct converted visitors.

The module at `/_/novabase/remoteconfig.mjs` shares the analytics visitor id:

```js
import { novaBaseRemoteConfig } from '/_/novabase/remoteconfig.mjs';
const rc = novaBaseRemoteConfig();
const cfg = await rc.get('checkout', { button: 'blue' });
const { variant, payload } = await rc.variant('checkout-button');
// on success: await rc.track('checkout-button', 'purchase');
```

## Watch while the app is open

A version change, including a rollback, invalidates the relevant key over the
existing realtime connection. The client fetches the new value without using a
cached HTTP copy. It only stages the value: `current()` still returns the active
version until the app calls `activate(version)`. Reconnect, foregrounding, and
periodic catch-up recover missed invalidations.

```js
const config = novaBaseRemoteConfig({ client });
const checkout = config.watch('checkout', ({version, value}) => {
    showConfigReadyPrompt(value, () => checkout.activate(version));
}, { fallback: { banner: 'Off' } });
// At a safe boundary, checkout.current().value is the active value.
// await checkout.stop() when leaving the app/view.
```
