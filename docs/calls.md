# NovaBase Calls

NovaBase Calls lets signed-in app users join private voice and video rooms on the NovaBase instance you host. Start here to run Calls on your VM, PC or server and embed it in your app. For both planned starter layouts and labeled controls, see [Call SDK templates](calls/templates.md).

| Status | What it means for your app |
|---|---|
| **Available now** | Private, member-only rooms; a browser Call SDK; a built-in WebRTC media server and authenticated TURN relay; camera, mic and supported browser screen sharing; per-connection media encryption. Build your own call interface around the SDK. |
| **Planned** | Business Meeting and Personal Call starter templates, call invitation and ringing signals, smarter group video delivery, and optional host-enabled end-to-end encryption. The [NovaBase template designs](calls/templates.md) show the planned layouts; the templates are not available yet. |

## How Calls work

- **Call SDK:** Your web app authenticates against NovaBase. Its signed-in users join rooms they belong to, and the SDK handles WebRTC signaling, publishes their media and receives the other participants' tracks. Room membership, signaling and media run on your own NovaBase instance. Use HTTPS for remote signaling and browser media permissions.
- **SFU (selective forwarding unit):** Each publisher sends the server up to one Opus audio track and one VP8 video track. The SFU forwards media to room participants without mixing or transcoding. The current SDK subscribes to every other publisher and uses one video layer; there is no per-viewer quality-layer selection yet.
- **TURN (relay):** WebRTC uses ICE to find a path. When a browser cannot take the direct path to the SFU, the included TURN server can relay the browser's media to it. TURN credentials are scoped to a call session; this relay only works with the local NovaBase SFU. You do not need a separate signaling, STUN or TURN service, a media provider account or a media API key.

Media is encrypted between each participant and the SFU with **DTLS-SRTP**. The SFU terminates that encryption and is part of the trusted path. Calls do not record media, and this is **not end-to-end encryption**. Optional end-to-end media encryption is planned as a setting the NovaBase host can turn on or leave off; there is no such switch today.

**Screen sharing takes the camera's place.** The SDK uses the same outgoing video slot for camera and screen. When the browser stops sharing, the SDK tries to restore the previous camera track if it is still live. Microphone audio uses its own track. Both planned templates use this same one-video-slot behavior; they do not send the presenter's camera and screen at once.

## Enable and deploy

Calls are off by default. For a local browser on the same machine:

```sh
NOVABASE_CALLS=1 ./novabase serve --http=127.0.0.1:8090
```

In PowerShell, set `$env:NOVABASE_CALLS = "1"` before running `./novabase.exe serve --http=127.0.0.1:8090`. On [AGT](../deploy/agt/host-with-agt.md), set the variables for your supervised Linux deployment and restart it. If using the separate [Termux installer](../deploy/agt/README.md), set them in its service launcher before the `exec ... novabase serve` line. No separate media binary is needed. On a phone, use an unprivileged listener port and keep power/network restrictions in mind. The local loopback setup is for testing; other devices cannot join it.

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

### Set up a remote host

1. Use a reachable IPv4 interface on the machine running NovaBase. Set `NOVABASE_CALLS_BIND_IP` to that specific local address, and `NOVABASE_CALLS_ADVERTISE_IP` to the IPv4 address clients can reach. If the machine is behind NAT, advertise the mapped external address and forward the required ports. A home PC behind carrier-grade NAT needs a reachable network path; turning Calls on does not create one.
2. Serve your app and the NovaBase signaling API over HTTPS. An HTTP-only reverse proxy does not forward WebRTC media or TURN. Allow the media UDP port (default `50000`), and allow and forward the enabled TURN listeners (default `3478` UDP and TCP; optional `5349` TCP for TLS). Keep the internal relay range closed to the internet.
3. If you enable TURN over TLS, set the TURN hostname to one covered by the trusted certificate. Supply the certificate chain and key, and expose the configured TURN TLS/TCP port. A dedicated reachable IP can use TCP 443 for TURN TLS if another service is not using it there. Restart after changing listener settings or renewing the cert files.
4. In **Studio → Operate → Calls**, confirm the listeners are enabled, create a room, and try it from two signed-in devices on different networks. Try an actual TURN path too, rather than assuming the HTTP health check proves media connectivity. Use `relayOnly` and `turnTransport` in the SDK when you need to isolate the relay path.

### Size your host and uplink

There is no NovaBase bandwidth plan or hosted media bill to buy. Your own host and network carry the traffic. Your residential ISP or VM provider can still impose an upload limit, traffic cap, or egress charges. Call quality depends on the host's CPU and network capacity, especially upload speed, and each participant's own connection. Packet loss, latency and concurrent calls matter too. Keep a laptop or home PC powered, awake and continuously connected if people rely on it.

In an all-camera room, each person sends an audio/video feed once, but the SFU sends a copy to each receiver. For example, if six publishers each send 1 Mb/s of video and all six receive the other five feeds, host video upload alone is roughly 30 Mb/s, before audio, protocol overhead and retransmissions. This is a sizing example, not a bitrate target or a benchmark. A TURN-relayed path still uses your host's connection.

Calls are single-node and IPv4. Current safety caps are 12 active participants per room, 48 active sessions and 192 transports per process, and three sessions per account. Actual capacity can be lower. Idle sessions expire after 90 seconds without an authenticated SDK request. Networks that block every configured transport cannot connect. Start small, measure real utilization, and leave upload headroom for calls and the rest of NovaBase.

## Create a room

Open Studio → Operate → Calls as a superuser. Pick a room ID such as `customer-support` and enter one `authCollectionId:recordId` per line. These are IDs, not the `users` collection name or email addresses. You can also manage rooms with:

- `GET /api/calls/admin/status`: listeners enabled/disabled, capacity, aggregate media and relay counts.
- `GET /api/calls/admin/rooms`: room configuration and member IDs.
- `PUT /api/calls/admin/rooms/{id}`: create or replace the room and its membership from `{ "name": "Customer support", "members": ["collectionId:recordId"] }`.
- `DELETE /api/calls/admin/rooms/{id}`: remove the room and disconnect its participants.

The administrative API uses an ordinary NovaBase superuser token. Only explicit members may join, including superusers who want to participate. Room settings persist in SQLite. Removing a member immediately disconnects their active sessions in that room. Regular users see only rooms they belong to, without the membership list. Pass the room ID to those users through your app. Adding a member does not send a call invitation or ring their device.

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
    let stream;
    try {
        stream = await call.capture({ audio: true, video: true });
        await call.join("customer-support", { stream });
    } catch (err) {
        stream?.getTracks().forEach((t) => t.stop());
        console.warn(err);
    }
};
document.getElementById("leave").onclick = () => call.leave({ stopTracks: true });
</script>
```

For listen-only mode, call `join(roomId)` without a stream. Use `listRooms()` for discovery, `publish(stream)` to add media, `setMuted(kind, true)` to mute a track, `replaceTrack(kind, track)` to switch devices, `shareDisplay()` to share a screen in browsers that support it, `unpublish()` to stop sending without leaving, and `stats()` for browser WebRTC statistics. Call `leave()` on hang-up and stop any app-owned capture you're not using. `relayOnly: true` forces your own TURN, and `turnTransport: "udp"`, `"tcp"` or `"tls"` isolates a specific transport for troubleshooting. WebRTC camera/microphone access requires HTTPS or a browser-recognized localhost secure context.

## Ringing and notifications

Joining a room today does **not** ring another user. NovaBase already provides [presence](presence.md) and [Web Push](web-push.md) for apps to build on, but Calls does not currently tie those to an incoming call, a ring acknowledgment, or an answer/decline flow.

An open web app can play its ringtone and display its own answer screen as long as the browser allows playback. Browsers commonly block autoplay with sound until a user interacts with the app. If audio is blocked, still show the visual incoming state. For a background web app, a permissioned push subscription and service worker can show a system notification that opens the call page. On iOS and iPadOS, Web Push requires adding the web app to the Home Screen. Delivery, display and sound depend on the browser, OS and user settings. A sent push is not proof that the device rang.

An installed PWA does not guarantee the native full-screen incoming-call experience on a locked phone. An app that needs native phone-call integration must use the platform's incoming-call facilities and still respect its permissions and call policies. NovaBase's planned part is the authenticated invite, ringing, answer, decline, cancellation and expiry signal flow; the app and host choose how their clients display and deliver it. See the [MDN autoplay guide](https://developer.mozilla.org/en-US/docs/Web/Media/Guides/Autoplay) and [WebKit's Web Push guidance](https://webkit.org/blog/13966/web-push-for-web-apps-on-ios-and-ipados/).

## Test

```sh
go test ./tools/calls ./apis
go build -o /tmp/novabase-calls ./examples/base
python examples/local-testing/calls_browser.py /tmp/novabase-calls
```

The browser test requires Chromium/Chrome and Python `websocket-client`. It uses isolated data and fake capture devices, confirms audio/video fan-out across three participants, and inspects the selected ICE transport in the browser. No remote deployment is contacted.
