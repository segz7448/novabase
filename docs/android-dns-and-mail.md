# Outbound DNS and auth email

NovaBase defaults to automatic DNS selection. On Linux, Windows, macOS, Docker and VPS installs it keeps the system resolver and its existing DNS, search paths and local hosts behavior. No setting or DNS helper is required on those platforms. When the NovaBase process detects Android at startup, it routes its outbound Go lookups through NovaBase's Android DNS transport. This also applies to Linux builds running in [AGT's own Linux environment](../deploy/agt/host-with-agt.md) when Android is detected or explicitly selected. Core SMTP, S3, backup storage and webhook clients can use the same policy. Go applications that embed NovaBase can use `core.OutboundResolver(app)` and `core.OutboundHTTPClient(app, timeout)` instead of changing their process-wide resolver.

## Android behavior

NovaBase first tries Android's `dnsproxyd` socket with the calling app's default network. This can respect Android's VPN and Private DNS configuration without reading `resolv.conf`, needing root, or starting a separate process. Android-native binaries are always detected. An Android-hosted Linux environment (such as a proot guest) is detected if it can see the Android resolver socket or Android kernel marker. Operators can set `NOVABASE_ANDROID=1` at startup if a sandbox hides both. If the socket is not available to the process, automatic mode tries its configured fallback DNS addresses. It does not replace a valid Android negative answer or an explicit policy denial with an answer from public DNS.

The built-in fallback order is `1.1.1.1`, `8.8.8.8`, `9.9.9.9`. A listed resolver is tried over UDP, then TCP when UDP times out, errors or returns a truncated packet. NovaBase can try other resolvers and retry within the DNS query deadline. Both A and AAAA records are supported. A partial CNAME chain is followed within a bounded depth and negative answers are handled without serving expired records. On Android NovaBase does not send queries to an implicit loopback port 53. It can only use a loopback DNS server if that address was deliberately supplied in settings. Ordinary non-Android system mode can still use a local DNS stub that the OS or container configured.

Fallback uses plain DNS, not an extension of Android Private DNS. Use privately controlled resolvers or set `dns.enabled: false` if public fallback is not acceptable. With fallback disabled on Android, NovaBase still uses Android's resolver but does not switch to public DNS; a sandbox that cannot reach that service can use manual resolvers explicitly. No code can resolve names if both Android DNS and the selected fallback are blocked. Existing IP connections and local health do not need outbound DNS.

The custom transport keeps at most 256 in-memory answers. An entry's expiry cannot exceed the DNS answer or CNAME TTL, or the configured cap. Negative entries need an SOA and are capped at 30 seconds. Failures such as timeouts and SERVFAIL are not cached. A detected change to the default Android network ID or connected interface addresses clears the cache. A sandbox may hide network changes; the TTL is still enforced and expired answers are never used as a fallback. The system resolver manages its own caching in normal non-Android mode.

## Settings

Use the superuser `GET /api/settings` and `PATCH /api/settings` endpoints. These settings use defaults when omitted on an existing installation.

| Setting | Default | Effect |
| --- | --- | --- |
| `dns.mode` | `auto` | `auto` selects system DNS on normal hosts and Android DNS with fallback on Android. `manual` uses only the supplied DNS servers. |
| `dns.enabled` | automatic | Set `false` to disable NovaBase's custom resolver and public fallback. On Android this means Android DNS only. On normal hosts automatic mode already uses the system resolver. |
| `dns.resolvers` | automatic | Up to eight literal IPv4/IPv6 addresses, optionally with a port. Required for manual mode. In Android auto mode this list replaces the built-in public fallback list. |
| `dns.timeoutMs` | `4000` | Per-query budget, including retries and fallback. Range 250 to 15000 ms. |
| `dns.cacheTtlCapSeconds` | `60` | Upper bound on cache TTL, 1 to 600 seconds. `0` uses the default. |
| `mailAsync.queueSize` | `64` | Maximum number of waiting auth mail jobs. One worker can be active in addition to waiting jobs. Range 1 to 512; `0` uses the default. |
| `mailAsync.retries` | `2` | Extra attempts after the first. Range 0 to 4. `0` disables retries, not background delivery. |

Example request body to select explicitly managed IPv4 and IPv6 DNS servers:

```json
{
  "dns": {
    "mode": "manual",
    "enabled": true,
    "resolvers": ["192.0.2.53", "[2001:db8::53]:53"],
    "timeoutMs": 4000,
    "cacheTtlCapSeconds": 60
  },
  "mailAsync": {"queueSize": 64, "retries": 2}
}
```

The IPs in this example are documentation addresses; replace them with reachable DNS servers. Apply mail server credentials only to the intended NovaBase instance through its authenticated settings, not shell commands, job payloads or logs.

## Auth mail and health

Login alerts, verification email and reset email run off the request path. Valid logins still return auth tokens when the mail server or DNS is down. Verification and reset requests still return the normal 204 and do not expose whether an account exists. After the database transaction commits, a bounded in-memory queue sends mail with capped retries for temporary errors. A full queue drops new work and logs the failure. Queued work is not durable across process restarts and expires after two minutes; a user can request verification or reset again after its two-minute cooldown. Auth login notification already sent or attempted for an origin will not be queued repeatedly for that same origin. OTP and MFA requirements for authentication are unchanged.

SMTP preserves the original configured hostname for TLS and authentication, even when the address was looked up by NovaBase. Sockets have deadlines. Outbound SMTP MIME rendering caps the combined raw message and attachments at 32 MiB before encoding. An explicit temporary SMTP rejection can be retried, but a disconnect at an ambiguous delivery point is not blindly replayed. Logs use a fixed mail category, attempt number and reason; they omit recipient addresses, message bodies, raw SMTP responses, and token-bearing mail links. NovaBase's development SQL output also omits interpolated statements, which could expose SMTP credentials.

`GET /api/health` remains a liveness check even during an outbound outage. A superuser sees the configured and effective DNS modes, whether the custom fallback policy is enabled, last successful lookup, most recent failure category, and live cache size. SMTP diagnostics show whether a recent delivery attempt reached the server greeting, `disabled`, `unknown`, or `stale`; a reachable greeting does not prove authentication, delivery or inbox arrival. Health output does not include DNS server addresses, SMTP credentials or diagnostic hostnames. Diagnostics do not send probe mail or block health responses.

## Migration from an Android DNS helper

1. Keep the current production instance and its DNS helper intact. Start a separate, loopback-only NovaBase canary with its own data directory and the Android build. The canary should use automatic DNS and no explicit loopback resolver.
2. Confirm the canary uses Android DNS or the direct configured fallback, resolves `smtp-relay.brevo.com`, and stays healthy through repeated logins. Check auth alert, verification and reset delivery to a dedicated test inbox with a verified test sender. Verify recovery from a controlled DNS failure and inspect the redacted logs.
3. After a passing real-device test and a planned production switch, remove the standalone helper only if no other process uses it. A passing desktop fixture or an Android cross-build is not evidence for this step. Do not remove existing helper configuration solely because this feature is present in the source tree.

The [local smoke test](../examples/local-testing/outbound_dns_smoke.py) uses a synthetic SMTP server and a DNS fixture. It checks login through repeat DNS failures, delivery retry, liveness, diagnostics and log filtering without sending real mail.

On a phone with Go and Python, run `bash deploy/agt/dns-canary.sh` from a separate checkout for an isolated device check. It builds for the visible runtime, connects to Brevo's SMTP port without authenticating, and runs the synthetic outage and retry test. It reports whether the tested process was an Android-native or a Linux-guest build. The script does not send real mail or stop any existing deployment or DNS helper.
