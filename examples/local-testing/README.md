# Local tests with a real NOVABASE server

Build the app and run the example from the repository root:

```sh
go build -o /tmp/novabase-test ./examples/base
python3 examples/local-testing/smoke.py /tmp/novabase-test
```

The example uses only the Python standard library and your locally built binary. It creates a temporary data directory, starts NOVABASE on an unused loopback port, creates test-only users and rules, and cleans up on exit. It intentionally does not accept a remote server URL, read existing app data, or require a production token.

The owner/peer/guest checks exercise the real Data API with ordinary users, not superuser shortcuts. The realtime check opens and closes a real SSE stream, verifies ordered catch-up, and makes sure an expired checkpoint returns `history_gap`. It also checks retry-safe publishing against a real SSE subscriber, feature flag rollout and rollback, and monitor notifications through a local pull worker with no external destination. Use this pattern for your own auth, storage and function integration tests. This is an isolated NOVABASE test instance, not a Firebase emulator or a Firestore-compatible client.
