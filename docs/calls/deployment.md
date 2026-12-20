# NovaBase Calls: relay deployment and rollback

**Verification:** the implementation has local integration coverage. Test real devices and independent networks before switching a live application to the new route. Keep its known-good fallback available.

## Why the network path matters

Signaling arriving over HTTPS or WebSocket does not prove media reachability. A loopback ICE candidate points each browser back to its own device, and an HTTP tunnel does not forward inbound UDP. Verify that each advertised candidate points to a reachable media listener. NovaBase filters non-routable candidates and verifies the configured relay's media and UDP TURN sockets before advertising them.

The phone remains the authority for calls, membership, SQLite, signaling, SFU and TURN. An outbound mutually authenticated QUIC connection reaches the dedicated NovaBase `calls-relay` process on a separately reachable node. Browsers speak normal WebRTC UDP or TURN UDP/TCP/TLS to that node. It forwards bounded packets/streams to the phone; it neither terminates WebRTC media encryption nor stores payloads or the app database. The separate node is not the temporary PCM/JPEG WebSocket route. No Cloudflare calls, external TURN, or R2 changes.

## Before deploying

1. Identify an authorized relay with inbound UDP for QUIC, media and TURN, and inbound TCP for TURN TCP/TLS. Confirm its public address and independent network paths. A device behind carrier NAT is not a public relay unless it has a reachable endpoint.
2. Provision purpose-specific control and relay identities and confirm how to rotate or revoke them. This build selects and fails over between explicitly provisioned relays. It does not automatically enroll nodes or discover an external trust directory.
3. Confirm how the host supervisor handles secrets, health, logs, restart and sleep. Have real devices on two independent networks and a third participant for group verification.

## Stage before cutover

- Pin one clean source revision. Build separately for Linux relay and Android ARM64 (`GOOS=android GOARCH=arm64 CGO_ENABLED=0 go build -tags nodynamic ./examples/base`). A successful cross-build does not prove supervisor startup. Use a disposable tenant and database for port, cert and route verification. Build and stage the previous binary/config from its known revision separately, without leaving an extra inactive deployment running.
- Snapshot the current NovaBase application using the normal database backup workflow and verify restoration to an isolated path. Capture existing binary/config identity, health and known-good fallback behavior before changing anything. Keep the existing `pb_data`, auth, storage, realtime and app deployment untouched during staging. The Personal Calls migration is additive. This combined build also migrates security-sensitive storage; follow the [security upgrade checklist](../security-upgrade.md) and verify that the previous binary starts against the restricted pre-upgrade backup on a separate copy. Do not start the previous binary against a database that has gone through the new security migrations.
- On the approved relay machine, provision a dedicated Calls trust root with a relay server Ed25519 certificate and a control client Ed25519 certificate. Each leaf must identify its expected peer name. Use an authorized provisioning path and keep private keys in the host's secret store. Only the public TURN TLS certificate and key for the browser endpoint belong on the phone; that TLS stream is passed through. If no trusted cert is available, leave TLS off and mark its proof unavailable.

```sh
# Use approved values, not examples, on an authorized staging relay.
novabase calls-relay \
  --bind "$RELAY_BIND_IP" --advertise "$RELAY_PUBLIC_IP" \
  --control-port 5443 --media-port 50000 --turn-port 3478 --turns-port 5349 \
  --ca "$CALLS_CA_PEM" --cert "$RELAY_CERT_PEM" --key "$RELAY_KEY_PEM" \
  --control-identity "$PHONE_CERT_SAN" --region "$RELAY_REGION"
```

Public relay firewall: UDP `5443`, UDP `50000`, UDP and TCP `3478`, TCP `5349` only when enabled. Do not open the internal allocation range. Permit outbound UDP from the phone to the relay. The phone-side bind stays loopback; do not change how its HTTPS API is currently fronted. Restrict dedicated QUIC admission to the purpose-specific trust root and exact roles. Do not use local development flags on either production process.

```sh
NOVABASE_CALLS=1
NOVABASE_CALLS_BIND_IP=127.0.0.1
NOVABASE_CALLS_ADVERTISE_IP=<validated-relay-public-ipv4>
NOVABASE_CALLS_MEDIA_PORT=50000
NOVABASE_CALLS_TURN_PORT=3478
NOVABASE_CALLS_EDGE_ADDRESS=<same-public-ipv4>:5443
NOVABASE_CALLS_EDGE_IDENTITY=<relay-certificate-dns-san>
NOVABASE_CALLS_EDGE_CA=<path-to-dedicated-calls-ca-pem>
NOVABASE_CALLS_CONTROL_CERT=<path-to-control-client-certificate>
NOVABASE_CALLS_CONTROL_KEY=<path-to-control-client-private-key>
# Set only with a functioning browser-trusted endpoint, also enabled on relay:
NOVABASE_CALLS_TURN_HOST=<name-on-public-turn-certificate>
NOVABASE_CALLS_TURNS_PORT=5349
NOVABASE_CALLS_TURN_CERT=<path-to-browser-trusted-certificate-chain>
NOVABASE_CALLS_TURN_KEY=<path-to-browser-trusted-key>
# Optional. List only approved app auth collection IDs for Personal Calls.
NOVABASE_CALLS_PERSONAL_COLLECTIONS=<auth-collection-id>
NOVABASE_CALLS_COLLECTION_SESSIONS=12
NOVABASE_CALLS_COLLECTION_TRANSPORTS=48
```

For reachable IPv6 use `::1` locally and one numeric globally routable IPv6 endpoint, with the QUIC endpoint written `[address]:port`. A relay path supports one address family at a time. A truly public NovaBase host may instead listen and advertise its own interfaces without enabling `EDGE_*`. Direct dual stack uses the primary IPv4 env values plus `NOVABASE_CALLS_BIND_IPV6` and `NOVABASE_CALLS_ADVERTISE_IPV6`; configure optional `NOVABASE_CALLS_TURN_HOST_IPV6` for a separate TLS hostname. Browser TLS TURN is withheld if the configured hostname/certificate does not match the route. External reachability testing remains necessary.

### Test host protection before enabling it on an Android host

`NOVABASE_CALLS_DEVICE_GUARD_FILE` optionally points to an absolute path for a trusted local supervisor report (not a web endpoint). The supervisor must atomically replace a private regular file with fresh `sampledAt` (RFC3339), `batteryPercent`, `batteryTempC` and boolean `charging`. Produce it every 10 to 15 seconds if the host API supports those measurements. Missing or stale reports should not be presented as real battery or temperature readings. A missing opted-in report limits video. On a high battery temperature or low uncharged battery the SFU and SDK limit video so existing audio can continue; critical readings also reject new calls. The active call recovers after two safe samples. The thresholds in source are conservative starting defaults; Operators must check actual device sensors and startup/screen-off behavior before enabling this on a live app. A guarded 503 with `reason=device_protection` is not permission to start a more resource-intensive fallback. Explain the pause honestly.

`NOVABASE_CALLS_CGROUP_GUARD=1` optionally reads current process cgroup-v2 effective memory/CPU limits where the OS exposes them. The guard limits video near a finite memory limit and restricts new calls near exhaustion; NovaBase does not set the supervisor's cgroup quotas or acquire Android permissions. If the host exposes no cgroup limit, Studio says no value is available. Separate controlled checks still need to prove the deploy supervisor/network survives screen-off and restart.

### Set up a provisioned standby

After an independent node has been authorized, give each edge its own exact DNS SAN under the same dedicated role trust root. The standby should have a different public address and failure domain, not just a second port on one host. Start the same relay binary on that host, then point `NOVABASE_CALLS_EDGE_ALTERNATES_FILE` at a private configuration JSON with one or two entries. Example keys (fill with approved values):

```json
[
  {
    "address": "STANDBY_PUBLIC_IP:5443",
    "identity": "STANDBY_EXACT_DNS_SAN",
    "mediaPort": 50000,
    "turnPort": 3478,
    "turnsPort": 0
  }
]
```

IPv6 uses brackets in `address`. Ports inherit the primary when omitted. To enable TURN TLS at the standby, set its `turnsPort` and its own browser-trusted `turnHost`, and optionally set `turnCert` and `turnKey` file paths for that name. Never put private key contents in the JSON. Check in Studio that both routes are healthy and one is Selected. Only the selected generation carries application calls. If it goes down, NovaBase retires old session and TURN grants and authorized SDKs join their same room on a ready standby with fresh ICE and TURN credentials. Existing calls are briefly Reconnecting rather than split across servers. A returning first-choice relay does not interrupt a currently healthy backup. When no admissible route is ready the API rejects new media and the app may use its verified fallback. Get explicit production proof for each deployed route and transport.

## Client integration

- Keep any existing application fallback in place and authorized by the app's current session/participant checks. Do not run both engines sending content at once. End the failed WebRTC peer before starting the fallback uplink. Keep the app feature flag and its immediate rollback switch. The fallback remains an app integration, not a built-in NovaBase SDK transport.
- Import `/api/calls/client.mjs` from the user's own NovaBase deployment; use the same ordinary app token. Prefer native ICE with `all` (non-TURN host route preferred by ICE). Run controlled TURN-only tests with `new NovaBaseCalls({token, relayOnly:true, turnTransport:'udp'|'tcp'|'tls'})`. Label UI `turn` only if browser selected a relay candidate. `sfu` means the selected browser ICE pair is not TURN; with an edge it may still traverse the NovaBase packet relay backhaul to the SFU.
- Do not label join, ring, ICE connected or an answer as Connected. Wait for `mediastate` with `state:'flowing'`, incoming RTP progress, outgoing RTP progress, and SFU feedback; compare both calling endpoints during proof because a client cannot prove the other browser decoded its track from its own stats. Listen-only and deliberately muted sessions need distinct honest UI. If voice/video RTP never arrives within the app's tested deadline, use fallback. Continue to label fallback separately.
- Use `personalcalls` for authenticated foreground invite changes. Record `ring` only when the called device presents the UI, not when push was accepted. Use the app's own permissioned notification layer in the background; this candidate does not supply native lock-screen telephony. Do not enable Personal Calls for a collection until the app has reviewed which records should be able to contact one another.
- Server restart destroys in-memory ICE/transport state by design. Answered call metadata survives, and an eligible SDK can obtain a new session and re-offer with its current capture. During an interface change on a healthy route, it first attempts in-place ICE restart. Retain the app fallback if restart recovery fails. Keep camera/mic off until consent; do not record; do not label this end-to-end encrypted.

## Cutover and rollback

1. First stage sign-in, database, storage, realtime, site HTTP and the existing fallback first. Verify Studio reports the authenticated relay/UDP readiness, then prove the complete [verification matrix](proof.md) from real devices. Network metrics, captions and identifiers need to be redacted to avoid exposing user tokens or IP addresses in shared screenshots.
2. Only after the gates are green, enable native-preferred for the pilot scope. Keep the fallback intact. Observe errors, both-direction media, uptime, RSS, CPU, thermal/battery behavior and complaints before widening. A relay disconnect shows Reconnecting while the SDK selects a fresh session. If no verified alternate is ready, retain the fallback.
3. On failed startup, media regression, resource/thermal issues or loss of authentication, restore the application’s existing fallback immediately. First switch the app back to its existing fallback without changing database storage. For a media-only rollback, retain the combined binary and disable the new Calls routes as needed. If the combined release itself must roll back after the security migrations, isolate the upgraded database and quiesce writers. The previous binary must use the verified pre-upgrade backup and matching configuration on a separate restore path, never the migrated database. Account for any post-snapshot writes before changing the live database; do not overwrite newer data or discard history. Verify login, data, storage, realtime and the existing fallback before restoring service. Keep the rollback artifacts outside the one active deployment.
