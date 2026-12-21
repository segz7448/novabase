# NovaBase Calls

NovaBase Calls lets signed-in app users join private voice and video rooms on the NovaBase instance you host. Start here to run Calls on your VM, PC or server and embed it in your app. For both starter code and design references, see [Call SDK templates](calls/templates.md).

| Status | What it means for your app |
|---|---|
| **Available now** | Private, member-only rooms; a browser Call SDK; a built-in WebRTC media server, authenticated TURN and a first-party relay mode; camera, mic and supported browser screen sharing; per-connection media encryption. Build your own call interface around the SDK. |
| **In development** | Automatic external relay enrollment, spatial simulcast, end-to-end encryption for group and personal invites, and native background incoming call UI. See [relay deployment guide](calls/deployment.md) and [proof status](calls/proof.md) before deploying. |

## How Calls work

- **Call SDK:** Your web app authenticates against NovaBase. Its signed-in users join rooms they belong to, and the SDK handles WebRTC signaling, publishes their media and receives the other participants' tracks. Room membership, signaling and media run on your own NovaBase instance. Use HTTPS for remote signaling and browser media permissions.
- **SFU (selective forwarding unit):** Each publisher sends the server up to one Opus audio track and one VP8 or VP9 profile 0 video track. The SFU forwards media to room participants without mixing or transcoding. The SDK can request VP9 temporal scalability (`scalableVideo: true`) where the browser and codec support it. A viewer can request full, base temporal, or audio-only subscriptions. This is one spatial layer; unsupported sources keep ordinary video.
- **TURN (relay):** WebRTC uses ICE to find a path. When a browser cannot take the direct path to the SFU, the included TURN server can relay the browser's media to it. TURN tickets expire after 10 minutes and are scoped to an authorized call session; this relay only works with the local NovaBase SFU. You do not need a separate signaling, STUN or TURN service, a media provider account or a media API key.

Media is encrypted between each participant and the SFU with **DTLS-SRTP**. The SFU terminates that encryption and is part of the trusted path. Calls do not record media, and this is **not end-to-end encryption**. Protected two-member rooms can require E2EE-capable clients with separately provisioned keys. The SDK never falls back from required E2EE to transport-only media.

**Screen sharing takes the camera's place.** The SDK uses the same outgoing video slot for camera and screen. When the browser stops sharing, the SDK tries to restore the previous camera track if it is still live. Microphone audio uses its own track. Both planned templates use this same one-video-slot behavior; they do not send the presenter's camera and screen at once.

## Enable and deploy

Calls are off by default. For a local browser on the same machine:

```sh
NOVABASE_CALLS=1 NOVABASE_CALLS_LOCAL_DEVELOPMENT=1 ./novabase serve --http=127.0.0.1:8090
```

In PowerShell, set `$env:NOVABASE_CALLS = "1"` and `$env:NOVABASE_CALLS_LOCAL_DEVELOPMENT = "1"` before running `./novabase.exe serve --http=127.0.0.1:8090`. For supervised deployments, configure these variables in the service environment only for the intended test scope.

| Environment variable | Default | Purpose |
|---|---|---|
| `NOVABASE_CALLS` | `0` | Set to `1` to start media and TURN listeners. |
| `NOVABASE_CALLS_LOCAL_DEVELOPMENT` | `0` | Explicit localhost-only media fixture. Never enable in production. |
| `NOVABASE_CALLS_BIND_IP` | `127.0.0.1` | Specific numeric IPv4 or IPv6 address for media and TURN. Use the interface address, not `0.0.0.0`, so UDP replies use the same address clients dialed. |
| `NOVABASE_CALLS_ADVERTISE_IP` | bind IP | Specific numeric public address in the same family as bind; a private address will not be advertised outside local test mode. |
| `NOVABASE_CALLS_MEDIA_PORT` | `50000` | UDP SFU port. `0` chooses a port for local testing. |
| `NOVABASE_CALLS_TURN_HOST` | advertised IP | Set to the browser-trusted certificate hostname for TLS. Plain TURN advertises the numeric media address. |
| `NOVABASE_CALLS_TURN_PORT` | `3478` | Client-facing TURN over UDP and TCP on the same port. Set to `0` to turn both off. |
| `NOVABASE_CALLS_TURNS_PORT` | `5349` | Optional TURN over TLS/TCP. Only opened when certificate and key are both set. |
| `NOVABASE_CALLS_TURN_CERT`, `NOVABASE_CALLS_TURN_KEY` | unset | PEM certificate chain and key. Clients must trust the certificate. Restart to reload renewed files. |
| `NOVABASE_CALLS_RELAY_MIN`, `NOVABASE_CALLS_RELAY_MAX` | `55000`, `55511` | Internal loopback UDP allocation range. Do not open this range to the Internet. |

### Set up a remote host

1. Use a reachable IPv4 or IPv6 interface on the machine running NovaBase. Set `NOVABASE_CALLS_BIND_IP` to that specific local address, and `NOVABASE_CALLS_ADVERTISE_IP` to the public address clients can reach. If the machine is behind NAT, advertise the mapped external address and forward the required ports. A home PC behind carrier-grade NAT needs a reachable network path; turning Calls on does not create one. For a host behind carrier NAT, follow the [first-party relay guide](calls/deployment.md).
2. Serve your app and the NovaBase signaling API over HTTPS. An HTTP-only reverse proxy does not forward WebRTC media or TURN. Allow the media UDP port (default `50000`), and allow and forward the enabled TURN listeners (default `3478` UDP and TCP; optional `5349` TCP for TLS). Keep the internal relay range closed to the internet.
3. If you enable TURN over TLS, set the TURN hostname to one covered by the trusted certificate. Supply the certificate chain and key, and expose the configured TURN TLS/TCP port. A dedicated reachable IP can use TCP 443 for TURN TLS if another service is not using it there. Restart after changing listener settings or renewing the cert files.
4. In **Studio → Operate → Calls**, confirm the listeners are enabled, create a room, and try it from two signed-in devices on different networks. Try an actual TURN path too, rather than assuming the HTTP health check proves media connectivity. Use `relayOnly` and `turnTransport` in the SDK when you need to isolate the relay path.

### Size your host and uplink

There is no NovaBase bandwidth plan or hosted media bill to buy. Your own host and network carry the traffic. Your residential ISP or VM provider can still impose an upload limit, traffic cap, or egress charges. Call quality depends on the host's CPU and network capacity, especially upload speed, and each participant's own connection. Packet loss, latency and concurrent calls matter too. Keep a laptop or home PC powered, awake and continuously connected if people rely on it.

In an all-camera room, each person sends an audio/video feed once, but the SFU sends a copy to each receiver. For example, if six publishers each send 1 Mb/s of video and all six receive the other five feeds, host video upload alone is roughly 30 Mb/s, before audio, protocol overhead and retransmissions. This is a sizing example, not a bitrate target or a benchmark. A TURN-relayed path still uses your host's connection.

The SFU stays on one control node. A direct public host can serve IPv4 and IPv6 in one room by setting `NOVABASE_CALLS_BIND_IPV6` and `NOVABASE_CALLS_ADVERTISE_IPV6` alongside its IPv4 variables. A separate CGNAT relay route uses one family at a time; alternates can use another family. Current safety caps are 12 active participants per room, 48 active sessions and 192 transports per process, and three sessions per account. Actual capacity can be lower. `NOVABASE_CALLS_COLLECTION_SESSIONS` and `NOVABASE_CALLS_COLLECTION_TRANSPORTS` can set lower per-auth-collection quotas. Separate app tenants sharing one collection share one quota. Idle sessions expire after 90 seconds without an authenticated SDK request. Networks that block every configured transport cannot connect. Start small, measure real utilization, and leave upload headroom for calls and the rest of NovaBase.

## Create a room

Open Studio → Operate → Calls as a superuser. Pick a room ID such as `customer-support` and enter one `authCollectionId:recordId` per line. These are IDs, not the `users` collection name or email addresses. You can also manage rooms with:

- `GET /api/calls/admin/status`: listeners enabled/disabled, capacity, aggregate media and relay counts.
- `GET /api/calls/admin/relay-audit`: superuser-only redacted relay health and selection history, plus aggregated TURN usage and rejection counts. Retained for up to seven days and 2,048 rows; no call payloads or credentials.
- `GET /api/calls/admin/rooms`: room configuration and member IDs.
- `PUT /api/calls/admin/rooms/{id}`: create or replace the room and its membership from `{ "name": "Customer support", "members": ["collectionId:recordId"] }`.
- `DELETE /api/calls/admin/rooms/{id}`: remove the room and disconnect its participants.

The administrative API uses an ordinary NovaBase superuser token. Only explicit members may join, including superusers who want to participate. Room settings persist in SQLite. Removing a member immediately disconnects their active sessions in that room. Regular users see only rooms they belong to, without the membership list. Pass the room ID to those users through your app. Adding a member does not send a call invitation or ring their device.

## Require end-to-end media in a two-member room

In Studio → Operate → Calls, choose **Require end-to-end-capable clients** on a private room with exactly two member accounts. Set `"requireE2EE": true` in the room admin API for the same policy. The server admits one current session per account and rejects normal or legacy session requests with `e2ee_policy`; changing the policy or protected membership ends active sessions. This is an admission policy, not server attestation that a client encrypted its frames.

This mode requires an application-supplied, independently authenticated key provider. NovaBase does not mint, distribute, store, or log media keys. Use a trusted app and its same-origin SDK/worker assets over HTTPS. If the app that supplies the code or the endpoints themselves are compromised, this mode cannot protect the call. The SFU still sees signaling and RTP routing metadata, packet timing and sizes. Calls does not record. A peer can capture content locally. This path is for pre-provisioned two-party rooms; it has no group epoch management or protected personal invite flow. Do not enable it for general users who do not have a provider.

```js
const call = new NovaBaseCalls({
  token: () => pb.authStore.token,
  requireEndToEndEncryption: true,
  e2eeKeyProvider: ({ room, signal }) => trustedAppKeys.takeForPeer(room, { signal }),
});
call.addEventListener("mediaencryption", ({ detail }) => {
  // Only mode === "sframe" reports observed protection. Do not use the room
  // setting, WebRTC connection events, or a TURN route as an encryption badge.
  renderEncryptionBadge(detail);
});
```

The application provider must independently verify both intended endpoints and bind the keys to a single call. It returns `{send: {audio, video}, receive: {audio, video}}`; each value is a separate, fresh, uniformly random 32-byte `Uint8Array`, with each sender's key matching the other endpoint's receiver for that media. Do not use passwords or auth tokens, put keys in URLs, or send them via the SFU/signaling service. Never issue a key package twice, including after a page reload, full leave, or on another browser or device. An in-call ICE restart retains its live workers and counters. `e2ee-pending` means protected frames have not yet been authenticated in both directions; `sframe` is reported only with recent protected-frame processing and genuine media progress. Setup or sustained verification failure reports unavailable, never transport-only. No `RTCRtpScriptTransform` browser support means no protected call, not a downgraded road.

For rollback, stop the candidate and restore the matching pre-upgrade database/config. Do not run an older server against a database with protected rooms: it does not know their policy. Migration rollback refuses to discard installed protected-room policies.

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

For listen-only mode, call `join(roomId)` without a stream. Use `listRooms()` for discovery, `publish(stream)` to add media, `setMuted(kind, true)` to mute a track, `replaceTrack(kind, track)` or `switchCamera()` to switch devices, `shareDisplay()` and `stopDisplayShare()` to share a screen in browsers that support it, `unpublish()` to stop sending without leaving, and `stats()` for browser WebRTC statistics. Call `leave()` on hang-up and stop any app-owned capture you're not using. `relayOnly: true` forces your own TURN, and `turnTransport: "udp"`, `"tcp"` or `"tls"` isolates a specific transport for troubleshooting. WebRTC camera/microphone access requires HTTPS or a browser-recognized localhost secure context.

`reconnect()` attempts an authenticated in-place ICE restart of existing peer legs; it replaces only an unsupported or failed leg. When an active relay is retired, the SDK obtains a fresh room session on the standby rather than trying to reuse ICE or TURN grants from the old generation.

Use `setVideoQuality("auto" | "full" | "base" | "audio", participantId?)` to select which video to receive. Pass `scalableVideo: true` on supported publishers to request `VP9 L1T2` (a base temporal layer plus enhancement frames at the same resolution). `scalablevideo` tells whether the browser accepted the requested encoder setting; `videoLayered` on a roster item reflects observed enhancement packets. Base selection does not lower spatial resolution, and base and full look the same on non-layered sources. The room stats endpoint exposes bounded packet counts, not call content. Auto uses repeated incoming jitter or loss measurements, a cooldown, and staged recovery. Outgoing bitrate, audio activity, concealment and jitter buffer measurements depend on each browser's WebRTC stats.

## Ringing and notifications

Joining a group room does **not** ring another user. In configured `NOVABASE_CALLS_PERSONAL_COLLECTIONS`, use `invite(callee, { mode })`, `callAction(id, action)`, `listPersonalCalls({ history: true })`, and `watchPersonalCalls(signal)` for authenticated invitations and foreground events. The invite is visible to its two participants, and only one eligible callee device can win the answer. The winning device and the original caller can join the returned media room. A closed caller or callee view is not automatically a hangup; apply app policy and explicit `end`.

Show `mediastate` as Waiting until it reports actual input RTP progress, outgoing RTP progress and SFU receipt feedback. This is not a claim that a remote browser decoded the media; confirm that from the other endpoint. SDK route labels are `sfu` (non-TURN) and `turn`. The application should label its own WebSocket fallback separately. `quality` and `speaker` events report only available browser data. A brief gap can read Reconnecting instead of a false Connected state.

An open web app can play its ringtone and display its own answer screen as long as the browser allows playback. Browsers commonly block autoplay with sound until a user interacts with the app. If audio is blocked, still show the visual incoming state. For a background web app, a permissioned push subscription and service worker can show a system notification that opens the call page. On iOS and iPadOS, Web Push requires adding the web app to the Home Screen. Delivery, display and sound depend on the browser, OS and user settings. A sent push is not proof that the device rang.

An installed PWA does not guarantee the native full-screen incoming-call experience on a locked phone. An app that needs native phone-call integration must use the platform's incoming-call facilities and still respect its permissions and call policies. The app and host choose how to deliver background notifications. A sent push never marks a call as ringing. See the [MDN autoplay guide](https://developer.mozilla.org/en-US/docs/Web/Media/Guides/Autoplay) and [WebKit's Web Push guidance](https://webkit.org/blog/13966/web-push-for-web-apps-on-ios-and-ipados/).

## Test

```sh
npm --prefix ui ci
go test ./tools/calls ./apis
go build -o /tmp/novabase-calls ./examples/base
python examples/local-testing/calls_browser.py /tmp/novabase-calls
```

The browser test requires Chromium/Chrome and the pinned Playwright package in `ui`; `--edge` also uses OpenSSL for disposable, local-only identity fixtures. It uses isolated data and fake capture devices, confirms audio/video fan-out across three participants, and inspects the selected ICE transport in the browser. No remote deployment is contacted.
