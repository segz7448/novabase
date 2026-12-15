# Crash and error reporting

NovaBase collects crash and error reports from your apps, groups them by error signature, and tracks occurrence counts and resolution state in Studio. It replaces a hosted service like Crashlytics or Sentry for apps already talking to NovaBase: one more endpoint in the same binary, data in the same SQLite database and backups, $0.

Open **Studio > Operate > Crash reports** for the grouped list. Each row shows the error, kind, app label, total occurrences, last seen, and status, with **View** (stack traces and context per report), **Resolve**/**Reopen** and **Delete**.

## Reporting from a browser app

The module at `/_/novabase/crash.mjs` captures `window` errors and unhandled promise rejections automatically and reports them:

```js
import { novaBaseCrash } from '/_/novabase/crash.mjs';
const crash = novaBaseCrash(pb, { app: 'shop', version: '1.2.0' });
// manual: crash.capture(error, { cartSize: 3 })
// stop auto capture: crash.stop()
```

Passing an authenticated SDK client attaches the user id to each report; without one, reports are anonymous. A burst of the same error (for example an error inside a render loop) collapses into one report per 10 seconds in the module.

## Report API

`POST /api/novabase/crash/report` needs no login (crashes happen for logged-out users) and is rate limited to 30 reports per minute per IP (HTTP 429 beyond that). Body limits: message 500 chars, stack 8000, data 4 KB.

```json
{
  "message": "Cannot read properties of null (reading 'id')",
  "stack": "TypeError: ...\n    at render (app.js:10:5)",
  "kind": "error",
  "app": "shop",
  "version": "1.2.0",
  "platform": "Mozilla/5.0 ...",
  "url": "/cart",
  "data": {"cartSize": 3}
}
```

`kind` defaults to `error`; use `unhandledrejection` or your own lowercase label. The response is the report id and its group id.

## Grouping and retention

Reports group by a fingerprint of the normalized message (numbers, hex ids and quoted strings blanked out) plus the top three stack frames, so the same bug lands in one group across line-number shifts, while different bugs sharing a call site stay apart. A resolved group reopens automatically if the error occurs again. Each group keeps its newest 50 reports; a daily sweep removes resolved groups idle for 30 days and caps total stored reports at 20,000.

## Admin API

All superuser-only:

- `GET /api/novabase/crash/groups?status=open|resolved&cursor=&limit=` lists groups by last seen.
- `GET /api/novabase/crash/groups/{id}` returns the group plus its 20 newest events.
- `GET /api/novabase/crash/groups/{id}/events?cursor=&limit=` pages the group's events.
- `PATCH /api/novabase/crash/groups/{id}` with `{"status":"resolved"}` or `{"status":"open"}`.
- `DELETE /api/novabase/crash/groups/{id}` removes the group and its events.
