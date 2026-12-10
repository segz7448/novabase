# Roll out a feature with a flag

In **Studio → Feature flags**, create a Boolean flag with a stable key such as `checkout_beta`. Pick a default value and an alternate rollout value, then choose the percentage of signed-in accounts that get the alternate value. Set the percentage to `0` for the default everywhere and `100` for the rollout value everywhere. Raising the percentage keeps earlier members of the cohort. Lowering it removes some of them. Clients must fetch or evaluate the flag again to see an update.

Each configuration change publishes a version. Studio shows the current version, up to 100 retained versions per flag, and the superuser ID and time for each change. Restore a previous version from the flag's history. This publishes a new version with the old configuration, without rewriting history. Up to 100 flags can be saved in an instance.

A signed-in client can fetch only the evaluated result for its own account:

```text
GET /api/novabase/flags/checkout_beta/evaluate
Authorization: <account token>
```

The response contains `key`, `version`, and `enabled`. A missing key returns 404. Set a safe fallback in your app. A flag controls behavior but is not an access rule; protect sensitive data and actions separately.

| Superuser-only operation | Request |
| --- | --- |
| List current flags | `GET /api/novabase/flags` |
| Get history | `GET /api/novabase/flags/{key}/history` |
| Create or update | `PUT /api/novabase/flags/{key}` with `defaultEnabled`, `rolloutEnabled`, `rolloutPercent`, and `expectedVersion` (0 to create) |
| Roll back | `POST /api/novabase/flags/{key}/rollback` with the earlier `version` and the current `expectedVersion` |

A stale expected version returns 409 instead of overwriting a newer update. Go apps can use `featureflags.Evaluate(app, auth, key)` for server-side checks without an HTTP round trip.
