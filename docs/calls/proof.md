# NovaBase Calls proof status

This is a local build report, not live deployment sign-off. No production system or physical cross-network devices were used. Chromium received synthetic audio/video on one workstation. An independent relay *process* used a different local address and forwarded media over an outbound, mutually authenticated QUIC link. Local-only loopback in that fixture is expected; it is not proof that production SDP is clean.

| Required gate | Local evidence | Still required |
|---|---|---|
| 1. Voice across two real networks | Two synthetic browser peers exchanged audio through the relay before the kill test; higher-count audio RTP parsed. | Real devices on different networks, both directions audible and nonzero audio level. |
| 2. Real two-way video and controls | Three browsers through the relay passed direct WebRTC, TURN UDP and TURN TCP. In the first sample of the recorded relay run the direct paths had 74 audio packets and 30 decoded video frames across six receive legs. All three SDKs reported flow. | Two-device recording of camera off/on, speaker route, facing change, minimize and recovery. |
| 3. Three-person group voice/video | Three peers each published audio and video and decoded both other feeds across all three local transports. A six-peer run also decoded all 30 receiving legs with VP9 profile 0 in each mode. | Repeat on separate devices and real external networks. Local VP9 L1T2 selection test decoded 26 frames on the base receiver and 52 on the full receiver of the same source over the same window. |
| 4. Screen share stop and camera restore | A Chromium fixture injected a synthetic display source, verified the other browsers kept decoding this source, and verified explicit stop restored the original still-live camera. | Record real browser chooser start/stop, verify remote content then camera again. |
| 5. Call lifecycle | Local API fixture proved ringing receipt, one winning answer under two concurrent eligible devices, wrong-device join denial, busy, decline, cancel, hangup, participant-only history. Scratch DB deadline injection exercised both expiry and no answer. | Production UI lifecycle and real-time deadline observations. |
| 6. No loopback in remote SDP | Final SDP allowlist and unit validation reject candidates outside the exact configured endpoint. TURN's internal allocation socket address is translated to a public alias for production; local test mode deliberately uses loopback addresses. | Capture a real public session's SDP/candidate types on both remote browsers, including TURN, with no loopback/private addresses. |
| 7. Relay process loss | Two local browsers moved to Reconnecting and recovered two-way audio/video on a separate ready relay: 6.24 s via non-TURN SFU, 6.23 s via forced TURN UDP. In that TURN run received 49 and 51 audio packets and decoded 20 frames each in the first recovered sample. Previous sessions returned 404 and restarting primary did not interrupt the backup. | Kill the chosen public relay during live calls with independent device networks and record recovery and SDK state. Validate TURN TCP/TLS and admission/revocation on both public nodes. |
| 8. Screen-off/restart | Android ARM64 target cross-built; no Android runtime claim. In-place ICE restart changed credentials on three connections and resumed media without changing the session. The opt-in phone guard was exercised with injected 48°C and 6% readings: new joins were refused (HTTP 503), three active peers saw 150/150/146 audio packets and no video, and restored cooling resumed 60 decoded frames each without rejoin. | Actual Android screen off, then supervisor restart and observed browser/app behavior; verify new ICE session or fallback plus thermal/battery logs. |
| 9. Quotas, CPU and RAM | Six 320x240 synthetic peers (30 subscriptions) passed on the local workstation. An 8.02 s sampling window measured 10.4% of one server CPU core and 112.1 MiB peak sampled server RSS. An additional authenticated join hit the configured per-auth-collection HTTP 429. | Repeat on the target host at a declared target with real phones and upload/thermal/battery monitoring. Separate address families and remote tenant policy may change capacity. |
| 10. Media/history authorization | Local room allowlist, wrong account/session, wrong answered device, history privacy, invite removal and recycled identity tests passed. TLS TURN through a separate first-party relay authenticated a local certificate and fresh grant, then rejected the same grant after expiration. Redacted relay selection/retirement persisted in SQLite; a regular account could not read the audit. | Test public relay admission/revocation under the operator’s trust configuration, browser TURN TLS from both networks and nonparticipant attempts against the actual deployments. |

On the final candidate `go test ./...` passed in 82 packages, and the Calls race suite passed three runs. Earlier six-peer load proof exercised all 36 non-TURN connections. The updated combined browser regression exercised true ICE restart, temporal layers, device guard hold/recovery, TURN failover and redacted audit in Studio. Final TURN UDP failover recovered in 12.26 s in that run (94 audio packets and 38 decoded frames for each peer); repeated timings vary. Android ARM64 compiled to a 55,771,430-byte binary; it was not executed. The starter module passed JavaScript syntax verification only, not a real device control walkthrough.

The 2048 value shown by the relay is a bounded recent UDP endpoint table, not a tested number of calls. Browser route labels distinguish SFU and TURN, not a peer-to-peer media claim. Direct dual-stack proof relayed Opus RTP from an IPv4-only to an IPv6-only peer in one process; the IPv6 TURN UDP allocation also passed. A single CGNAT relay route is still one address family at a time. There is no active E2EE or recording switch in this candidate; the SFU is trusted and recording is disabled. The SDK refuses a policy that requires E2EE before signaling instead of downgrading it. A real public relay, external trust enrollment and physical device run are not covered by these results. Keep the existing application fallback available.

Reproduce locally from a clean checkout:

```sh
npm --prefix ui ci
npm --prefix ui run build
go test ./...
go test -race ./tools/calls -count=3
go build -o /tmp/novabase-calls ./examples/base
python3 examples/local-testing/calls_browser.py /tmp/novabase-calls --edge --media-screenshot /tmp/calls-relay.png
python3 examples/local-testing/calls_browser.py /tmp/novabase-calls --edge --participants 6 --vp9 --measure
python3 examples/local-testing/calls_browser.py /tmp/novabase-calls --edge --device-guard
python3 examples/local-testing/calls_browser.py /tmp/novabase-calls --edge --vp9 --temporal
python3 examples/local-testing/calls_browser.py /tmp/novabase-calls --failover direct
python3 examples/local-testing/calls_browser.py /tmp/novabase-calls --failover udp --vp9 --temporal --device-guard --failover-screenshot /tmp/calls-failover.png
node examples/local-testing/calls_quality_test.mjs
```

Capture for each live gate: test time, build SHA, phone/relay OS, separate network labels, candidate types, audio/video RTP receive deltas and audio levels, decoded frames, elapsed recovery, CPU/RSS/temperature sampling window, outcome and succinct failure reason. Do not include passwords, TURN credentials, private host details, call content, device identifiers or full SDP in a public proof report.
