# Local tests with a real NOVABASE server

Build the app and run the example from the repository root:

```sh
go build -o /tmp/novabase-test ./examples/base
python3 examples/local-testing/smoke.py /tmp/novabase-test
```

The example uses only the Python standard library and your locally built binary. It creates a temporary data directory, starts NOVABASE on an unused loopback port, creates test-only users and rules, and cleans up on exit. It intentionally does not accept a remote server URL, read existing app data, or require a production token.

The owner/peer/guest checks exercise the real Data API with ordinary users, not superuser shortcuts. The realtime check opens and closes a real SSE stream, verifies ordered catch-up, and makes sure an expired checkpoint returns `history_gap`. It also checks retry-safe publishing against a real SSE subscriber, feature flag rollout and rollback, and monitor notifications through a local pull worker with no external destination. Use this pattern for your own auth, storage and function integration tests. This is an isolated NOVABASE test instance, not a Firebase emulator or a Firestore-compatible client.

## Full disk test (Linux)

`disk_full_smoke.py` fills a filesystem until the kernel returns `ENOSPC`, then
checks that the server stays up, the failed write leaves no row or change event,
the retry commits once, and SQLite passes `quick_check` after a process kill. It
needs an empty, dedicated mount of at most 32 MiB:

```sh
unshare -Ur -m bash -c 'mount --make-rprivate / && mkdir -p /tmp/nb-full &&
  mount -t tmpfs -o size=24M tmpfs /tmp/nb-full &&
  python3 examples/local-testing/disk_full_smoke.py ./novabase /tmp/nb-full'
```

This is not a power loss test.

## Crash recovery qualification (Linux)

`reliability_qualify.py` runs concurrent readers and `If-Match` writers against a
disposable server, hard-kills it on a fixed schedule, and after every restart
checks that each acknowledged write is present, that the change feed has no gap
or repeat, and that neither write-ahead log grew past its bound:

```sh
python3 examples/local-testing/reliability_qualify.py ./novabase --seconds 900 --kills 12
```

It kills the process only. This is not a power loss or device test.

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
## Routed Chromium and Firefox Calls

This Linux-only fixture runs two real browser engines with synthetic devices on
separate routed subnets. The router, clients and NovaBase server are disposable
network namespaces with no uplink. The test does not discover or contact a live
server, use existing app data, or change the host network. It checks progressing
audio RTP and decoded video on both sides, SDK media state backed by SFU receiver
feedback, rejection of an outsider, and only the intended SFU ICE candidate.

Use Linux with unprivileged user/network namespaces and veth support, `ip`,
`nsenter`, OpenSSL, curl, Go, Node and the UI's locked Playwright dependency. Use
the Playwright Firefox executable (not a stock Firefox binary). The fixture
uses an ephemeral TLS certificate and never changes a browser trust store.

```sh
npm --prefix ui ci
(cd ui && npx --no-install playwright-core install firefox)
go build -mod=readonly -tags nodynamic -o /tmp/novabase-calls ./examples/base
export CHROME_BIN=/path/to/chromium-or-google-chrome
export FIREFOX_BIN=/path/to/playwright/firefox/firefox
for transport in direct udp tcp; do
  bash examples/local-testing/calls_routed_browser.sh /tmp/novabase-calls "$transport" || exit
done
```

Set `CALLS_PROOF_DIR` to an existing directory to capture real browser
screenshots. The TURN runs force the requested client-to-TURN protocol; the
fixture does not certify TURN/TLS, Safari, physical networks, or device controls.

For the protected-room regression, use the same routed fixture. The fixture
creates disposable keys independently of the server and verifies that wrong
keys do not produce decoded video, report encryption active, or downgrade:

```sh
CALLS_FIXTURE_E2EE=required bash examples/local-testing/calls_routed_browser.sh /tmp/novabase-calls direct
CALLS_FIXTURE_E2EE=wrong-keys bash examples/local-testing/calls_routed_browser.sh /tmp/novabase-calls direct
```

Regenerate the embedded SFrame dependency from its exact lockfile with
`npm --prefix apis/callclient/dependencies ci --ignore-scripts` and
`npm --prefix apis/callclient/dependencies run build`. No CDN or npm is required
at runtime. The generated modules use the pinned upstream implementation;
the NovaBase adapter sets up the transforms and reports verified media state.

## Paired instance failure test (Linux)

`instance_sync_chaos.py` writes to both sides of a paired setup while killing
either or both processes at random, then requires identical records, every
acknowledged write and no conflicts:

```sh
python3 examples/local-testing/instance_sync_chaos.py ./novabase 20 1
```
