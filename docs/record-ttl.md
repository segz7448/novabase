# Record auto-expiry (TTL)

Rows delete themselves once a chosen date field is in the past: sessions, one-time codes, temporary shares, pending invites. No cleanup job in app code; the sweep runs every minute inside the binary. Rows with an empty date field are kept. This matches Firestore TTL and DynamoDB TTL.

Open **Studio > Build > Auto-expiry**: pick a collection and one of its date fields, add the rule. Adding a rule sweeps right away, so an expired backlog clears immediately. **Sweep now** runs it on demand.

## API

All superuser-only:

- `PUT /api/novabase/ttl/rules` with `{"collection":"sessions","field":"expires"}` adds a rule. The collection must exist and the field must be a date field. The response includes an immediate sweep report.
- `GET /api/novabase/ttl/rules` lists rules.
- `DELETE /api/novabase/ttl/rules` with the same body removes one rule; expired rows then stay.
- `POST /api/novabase/ttl/sweep` runs the sweep and returns per-rule delete counts.

Expiry is minute-granularity: a row can outlive its timestamp by up to one sweep interval. Deleting the rule stops future sweeps; it never restores rows.
