# Local tests with a real NOVABASE server

Build the app and run the example from the repository root:

```sh
go build -o /tmp/novabase-test ./examples/base
python3 examples/local-testing/smoke.py /tmp/novabase-test
```

The example uses only the Python standard library and your locally built binary. It creates a temporary data directory, starts NOVABASE on an unused loopback port, creates test-only users and rules, and cleans up on exit. It intentionally does not accept a remote server URL, read existing app data, or require a production token.

The owner/peer/guest checks exercise the real Data API with ordinary users, not superuser shortcuts. The realtime check opens and closes a real SSE stream, verifies ordered catch-up, and makes sure an expired checkpoint returns `history_gap`. It also checks retry-safe publishing against a real SSE subscriber, feature flag rollout and rollback, and monitor notifications through a local pull worker with no external destination. Use this pattern for your own auth, storage and function integration tests. This is an isolated NOVABASE test instance, not a Firebase emulator or a Firestore-compatible client.

## Sustained load test

Open **Actions → NovaBase soak test → Run workflow** on the public `novabase`
branch, then select 15, 30 (default), or 60 minutes. The test is manual only.
It uses a standard GitHub-hosted Linux runner without artifacts or caches. It
starts a fresh server on loopback with temporary data and synthetic users; it
never sends load to a shared server or deploys anything. For a short local check
on Linux, run:

```sh
python3 examples/local-testing/soak.py /tmp/novabase-test --seconds 60
```

Eight workers each attempt a cycle twice a second: list records, update and
read back a worker-owned fixture, or create and delete an extra fixture. The
run summary reports request counts, per-operation p50/p95/p99 latencies, failed
request sequences, server RSS, and temporary file size. A request failure,
missing operation, early exit, failed post-run integrity check, or a breached
latency, throughput, or resource bound fails the job. This is a steady CRUD
regression check, not a maximum-throughput benchmark or a multi-node test.
