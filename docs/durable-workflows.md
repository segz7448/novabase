# Durable workflows

Use **Studio → Workflows** or `POST /api/novabase/workflows` as a superuser.
Review the step targets before starting. Existing queues and NovaFunctions run
with the same host and service privileges they normally have; do not expose
this endpoint to application users or accept unreviewed workflow definitions.

```json
{
  "name": "ship-report",
  "input": {"reportId": "report-123"},
  "steps": [
    {"name": "prepare", "kind": "function", "target": "make_report", "attempts": 3},
    {"name": "cooldown", "kind": "wait", "seconds": 60},
    {"name": "review", "kind": "approval"},
    {"name": "send", "kind": "queue", "target": "report-delivery"}
  ]
}
```

* `function` invokes a local NovaFunction as the system. Explicit non-2xx
  status and thrown errors fail the attempt and retry with exponential delay.
* `queue` enqueues a job into an existing, named queue. The workflow advances
  only after that job completes; dead or missing jobs fail the run.
* `wait` persists a due time of 1 second to 30 days. An elapsed timer advances
  after restart without sleeping for the original interval again.
* `approval` pauses until a superuser approves or rejects the matching version.

Function and queue payloads contain the original `input`, `runId`, `stepId`,
`step`, `attempt` (the workflow attempt, or zero for queues), and `previous`
(the most recent function or queue result, even across timers or approvals).
Each output is capped at 64 KiB and stored locally for the next step. Do not
return credentials, and remember a subsequent queue may send its payload to its
configured destination. Use the
stable `stepId` in a downstream idempotency check. SQLite transactionally stores
workflow transitions and queue submissions. A crash after a function performs an
external action but before SQLite commits the checkpoint can retry that action.
Interrupted function claims are eligible to retry after their five-minute lease.
Do not rely on exactly-once external side effects. Cancellation prevents the
workflow from starting later steps; it does not interrupt a running function or
unsend a queue job. Function inputs and the snapshot of the definition are
visible to superusers. Do not include secrets; use the function secret store.
Output values and raw error strings are not displayed in workflow history.

| Method | Endpoint | Result |
| --- | --- | --- |
| POST | `/api/novabase/workflows` | 201 and the run ID |
| GET | `/api/novabase/workflows` | latest 100 runs |
| GET | `/api/novabase/workflows/{id}` | current definition, state, version and event history |
| POST | `/api/novabase/workflows/{id}/decision` | `{ "version": "...", "decision": "approve" }` or `reject`; stale actions return 409 |
| POST | `/api/novabase/workflows/{id}/cancel` | `{ "version": "..." }`; stale actions return 409 |

Runs accept up to 32 steps and 64 KiB of input and run with at most two local
function workers. There may be up to 100 active workflows. The server retains
terminal run history for 30 days. The sequence and its input are snapshotted at
start; local function implementation and queue configuration should remain
compatible until active runs complete. A rejected or failed workflow is
terminal; start a reviewed new run rather than mutating history.
