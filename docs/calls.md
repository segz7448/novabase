# Native NovaBase Calls

NovaBase Calls adds private voice/video rooms, a browser SDK, a selective forwarding unit (SFU), and a bundled TURN server. The client uploads one Opus audio track and one VP8 video track; NovaBase forwards those tracks to the other participants without mixing or transcoding. Signaling, room membership, and media run in the NovaBase process. No external signaling, STUN, TURN, CDN, API key, or hosted provider is used. Media is encrypted in transit with DTLS-SRTP on each leg. It is **not** end-to-end encrypted across the SFU, which must be trusted, and NovaBase does not record it.

## Enable and deploy

Calls are off by default. For a local browser on the same machine:

```sh
NOVABASE_CALLS=1 ./novabase serve --http=127.0.0.1:8090
```

In PowerShell, set `$env:NOVABASE_CALLS = "1"` before running `./novabase.exe serve --http=127.0.0.1:8090`. On AGT/Termux, set the same environment variables in the service launcher before the `exec ... novabase serve` line, then restart the service. No separate media binary is needed. On a phone, use an unprivileged listener port and keep power/network restrictions in mind. The local loopback setup is for testing; other devices cannot join it.

| Environment variable | Default | Purpose |
|---|---|---|
| `NOVABASE_CALLS` | `0` | Set to `1` to start media and TURN listeners. |
| `NOVABASE_CALLS_BIND_IP` | `127.0.0.1` | Specific local IPv4 address for media and TURN. Use the interface address, not `0.0.0.0`, so UDP replies use the same address clients dialed. |
| `NOVABASE_CALLS_ADVERTISE_IP` | bind IP | IPv4 address reachable from clients. Use the mapped public address when the bind address is behind NAT. |
| `NOVABASE_CALLS_MEDIA_PORT` | `50000` | UDP SFU port. `0` chooses a port for local testing. |
| `NOVABASE_CALLS_TURN_HOST` | advertised IP | Client-facing IPv4 or DNS name for TURN. Use the TLS certificate's hostname with TLS. |
| `NOVABASE_CALLS_TURN_PORT` | `3478` | Client-facing TURN over UDP and TCP on the same port. Set to `0` to turn both off. |
| `NOVABASE_CALLS_TURNS_PORT` | `5349` | Optional TURN over TLS/TCP. Only opened when certificate and key are both set. |
| `NOVABASE_CALLS_TURN_CERT`, `NOVABASE_CALLS_TURN_KEY` | unset | PEM certificate chain and key. Clients must trust the certificate. Restart to reload renewed files. |
| `NOVABASE_CALLS_RELAY_MIN`, `NOVABASE_CALLS_RELAY_MAX` | `55000`, `55511` | Internal loopback UDP allocation range. Do not open this range to the Internet. |

For a remote deployment, serve your web app and the NovaBase signaling API via HTTPS, expose the configured media UDP port for direct calls, and forward the configured TURN UDP/TCP port and optional TURN TLS/TCP port. A reverse proxy that only forwards HTTP will not forward ICE or TURN; expose or forward the media ports separately. TURN over TLS may use a separately available port such as TCP 443 on a dedicated IP, if your firewall requires it and nothing else is listening there. An AGT phone behind carrier NAT needs a reachable network path before remote devices can dial it. The media server does not make an unreachable host publicly reachable.

The service is single-node and uses IPv4. A room allows up to 12 active participants, and the process caps active participants at 48, transports at 192, and sessions from a single account at three. Aggregate bandwidth and hardware may mean fewer concurrent open rooms at full capacity; these are safety limits, not benchmarks. Idle sessions expire after 90 seconds without an authenticated SDK request. NAT is supported through the configured TURN endpoints, but networks that block every configured transport cannot place calls. TURN credentials are per-session and cease authenticating when it ends. TURN only forwards UDP media to this NovaBase SFU, not to arbitrary peers, networks or ports.

## Create a room

Open Studio → Operate → Calls as a superuser. Pick a room ID such as `customer-support` and enter one `authCollectionId:recordId` per line. These are IDs, not the `users` collection name or email addresses. You can also manage rooms with:

- `GET /api/calls/admin/status`: listeners enabled/disabled, capacity, aggregate media and relay counts.
- `GET /api/calls/admin/rooms`: room configuration and member IDs.
- `PUT /api/calls/admin/rooms/{id}`: create or replace the room and its membership from `{ "name": "Customer support", "members": ["collectionId:recordId"] }`.
- `DELETE /api/calls/admin/rooms/{id}`: remove the room and disconnect its participants.

The administrative API uses an ordinary NovaBase superuser token. Only explicit members may join, including superusers who want to participate. Room settings persist in SQLite. Removing an invite immediately disconnects the member's active call in that room. Regular users only see rooms they're invited to, without the membership list. Send the room ID to invited users through your own app; this feature does not send invitations or provide a calling/ringing UI.

## Embed a call in your app

Import `/api/calls/client.mjs` from your NovaBase server. Give the SDK a regular user's existing NovaBase token or a callback that returns the current token. Never expose a superuser token in an app. For a separate web app origin, configure the appropriate NovaBase CORS origins and never send a user's token to an untrusted instance. Type declarations are in `clients/javascript/novabase-calls.d.mts`.

```html
<button id="join">Join call</button>
<button id="leave">Leave</button>
<div id="videos"></div>
<script type="module">
import { NovaBaseCalls } from "/api/calls/client.mjs";

// `pb` is your app's already signed-in NovaBase client.
const call = new NovaBaseCalls({ token: () => pb.authStore.token });
const videos = new Map();
const container = document.getElementById("videos");
call.addEventListener("track", ({ detail: { id, track } }) => {
    let video = videos.get(id);
    if (!video) {
        video = document.createElement("video");
        video.autoplay = true;
        video.playsInline = true;
        video.controls = true;
        video.srcObject = new MediaStream();
        videos.set(id, video);
        container.append(video);
    }
    video.srcObject.addTrack(track);
});
call.addEventListener("streamexit", ({ detail: { id } }) => {
    videos.get(id)?.remove();
    videos.delete(id);
});
call.addEventListener("disconnected", ({ detail }) => console.warn(detail.message));
call.addEventListener("error", ({ detail }) => console.warn(detail));

document.getElementById("join").onclick = async () => {
    const stream = await call.capture({ audio: true, video: true });
    try { await call.join("customer-support", { stream }); }
    catch (err) { stream.getTracks().forEach((t) => t.stop()); throw err; }
};
document.getElementById("leave").onclick = () => call.leave({ stopTracks: true });
</script>
```

For listen-only mode, call `join(roomId)` without a stream. Use `listRooms()` for discovery, `publish(stream)` to add media, `setMuted(kind, true)` to mute a track, `replaceTrack(kind, track)` to switch devices, `shareDisplay()` to share a screen in browsers that support it, `unpublish()` to stop sending without leaving, and `stats()` for browser WebRTC statistics. Call `leave()` on hang-up and stop any app-owned capture you're not using. `relayOnly: true` forces your own TURN, and `turnTransport: "udp"`, `"tcp"` or `"tls"` isolates a specific transport for troubleshooting. WebRTC camera/microphone access requires HTTPS or a browser-recognized localhost secure context.

## Test

```sh
go test ./tools/calls ./apis
go build -o /tmp/novabase-calls ./examples/base
python examples/local-testing/calls_browser.py /tmp/novabase-calls
```

The browser test requires Chromium/Chrome and Python `websocket-client`. It uses isolated data and fake capture devices, confirms audio/video fan-out across three participants, and inspects the selected ICE transport in the browser. No remote deployment is contacted.
