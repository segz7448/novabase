# Conditional batches

`POST /api/batch` is still all-or-nothing. Two optional keys per request control
what runs.

```json
{"requests": [
  {"method": "POST", "url": "/api/collections/payments/records", "body": {...}, "onError": "continue"},
  {"method": "POST", "url": "/api/collections/receipts/records", "body": {...}, "when": {"ok": [0]}},
  {"method": "POST", "url": "/api/collections/alerts/records",   "body": {...}, "when": {"failed": [0]}}
]}
```

- `when`: `ok` and `failed` list earlier requests by zero based position. All
  listed must match. Otherwise the request is skipped: status `424`,
  `"skipped": true`. A skipped request is neither ok nor failed.
- `onError`: `"abort"` (default) rolls back the whole batch. `"continue"` rolls
  back only that request, returns its error status and body in the results, and
  goes on. Its success events are not fired.
- A later aborting failure still rolls back everything, including earlier
  successful requests.
- Without `"onError": "continue"` a failure already stops the batch, so "step 2
  only after step 1 succeeded" needs no condition.
- In a batch using either key, requests run one after another, so custom request
  hooks run their code after `Next()` before the following request starts.
- A server without this feature ignores both keys and runs every request. Check
  the server version before relying on them.
