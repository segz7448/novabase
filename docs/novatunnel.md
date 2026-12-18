# NovaTunnel

Publish one HTTP app running on your phone or PC behind a NovaBase relay you run. The **connector** only makes outbound HTTPS connections. It doesn't listen for inbound connections or need router setup. The **relay** needs a reachable HTTPS listener, DNS for each tunnel hostname, and a certificate valid for those hostnames. NovaBase does not provision a domain, host, or certificate.

Studio → Extend → Tunnel and mail shows the setup steps. Run the relay and connector from the same NovaBase binary that includes the `tunnel` command; Studio does not control or probe these separate processes. Use a separate public origin and listener from NovaBase Studio or any private service. A hostile web app can still affect related browser sites (for example, through JavaScript cookies), so use a separate registrable domain for untrusted apps, not a sibling of an admin hostname. Bind the local app to loopback, and don't point the tunnel at a NovaBase admin interface, device management panel, or any service you don't intend to publish. Anyone can reach the app unless the app itself requires authentication.

## On the relay host

1. Run `novabase tunnel credential`. Keep the connector token private. Record only the printed `tokenSha256` digest in the relay config. Use a different credential for each host.
2. Create `tunnels.json`, replacing the example hostname and digest:

   ```json
   [{"host":"demo.apps.example.net","tokenSha256":"<64-character digest>"}]
   ```

3. Point the tunnel hostname at the relay and furnish the certificate chain and private key. Run:

   ```sh
   novabase tunnel serve --listen 0.0.0.0:443 --config tunnels.json --cert cert-chain.pem --key key.pem
   ```

   Use the correct address and port for your host. Linux may restrict binding ports below 1024; use your OS's normal least-privilege port binding or forwarding. To place another load balancer in front, use TCP pass-through so this relay still validates TLS SNI and sees connector upgrades.

## On the phone or PC

Set `NOVABASE_TUNNEL_TOKEN` in the process environment through your service or trusted local secret store. Run:

```sh
novabase tunnel connect --relay https://demo.apps.example.net --target 127.0.0.1:3000 --slots 4
```

The target is a numeric loopback IP and port (`127.0.0.1:3000` or `[::1]:3000`). The relay cannot select a different target. The connector verifies the relay's TLS certificate before sending its token. The default is to use the device's trust store; for your own CA, pass `--ca /path/to/ca.pem`. The app stays on the device, although the relay can read traffic after terminating visitor HTTPS. The last hop is plain HTTP on the device's loopback interface.

Use PowerShell's environment variable settings on Windows. On [AGT](../deploy/agt/host-with-agt.md), run the connector as a supervised process in AGT's own Linux runtime. On a separate Termux installation, use a Termux service and check that app's Android battery settings. Keep the app and connector running for the tunnel to remain reachable. No inbound phone port is needed.

## Behavior and limits

- Ordinary HTTP methods and bodies, streams, and HTTP/1.1 WebSocket upgrades are forwarded. `CONNECT`, `TRACE`, arbitrary TCP forwarding and UDP are not supported. Inbound request bodies are capped at 16 MiB. An active connection expires after 30 minutes; reconnect longer-lived app streams.
- The public host remains the `Host` sent to the app. The relay replaces `Forwarded` and `X-Forwarded-*` trust fields it recognizes, sets `X-Forwarded-For`, `X-Forwarded-Host` and `X-Forwarded-Proto`, and rewrites upstream `Set-Cookie` to host-only, Secure cookies. Do not configure the app to trust other arbitrary inbound identity headers. Do not rely on cookies scoped to other domains.
- Four outbound slots are kept by default. A busy or disconnected connector returns `503` briefly rather than automatically replaying a visitor request. Slots reconnect with backoff. This is not load balancing between different app deployments: every connector for a given hostname should serve the same app.
- Rotate or revoke a token by replacing or removing its digest in relay config and restarting the relay. Start the connector with the new token. Treat the relay and its operator like any other trusted public reverse proxy.

Linux integration test: `go test ./plugins/novatunnel`. The tunnel tests use local TLS and WebSocket sessions, not internet infrastructure.
