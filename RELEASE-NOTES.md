# NovaBase v0.1.2

NovaBase v0.1.2 adds project-first app setup, notification delivery, and eight realtime upgrades for apps that need to keep working offline.

## Projects and notifications

- Start in **Studio → Access → Projects**. Register Web/PWA, Android and iOS apps in the same project. Copy the Web config, or download `novabase-services.json` for Android and `NovaBaseService-Info.plist` for iOS. Set up Messaging separately when you need it.
- The Messaging console can compose, review, schedule and track campaigns. Target a user, installation, opt-in topic or audience filter. The SQLite outbox and in-app inbox track delivery attempts, app receipts and opens separately.
- Web Push and the inbox do not require Firebase. FCM, APNs and UnifiedPush are optional and off by default. FCM and APNs need operator-supplied credentials; UnifiedPush needs a compatible distributor. Local provider fixtures passed, but no live provider delivery is claimed.

## Realtime and offline

1. Online/offline watches show cached, pending, confirmed and conflicting changes.
2. Limited live queries keep the top results sorted and refill the list when records leave it.
3. Remote Config updates can be staged and activated when the app is ready.
4. Connection leases clean up stale presence and record last seen.
5. Record changes can queue durable local NovaFunction or workflow jobs, with retry history.
6. Foreground campaigns show in-app cards or banners to matching users while the app is open. Set start and end dates, a display cap and a conversion event. These are separate from push notifications.
7. Studio shows live test-device telemetry and can alert on client crash report spikes or reopened errors for a specific release.
8. Offline changes can commit as a single group. If the commit succeeds but the client loses the reply, it can retry without duplicating the changes.

## Hosting and operations

- Outbound DNS uses Android's resolver and configurable fallback on Android. Standard Linux, macOS and Windows hosts keep system DNS by default. Login alert, verification and password reset email runs off the request path, so SMTP or DNS failure doesn't block valid sign-ins.
- NovaWorkers add scoped JavaScript, durable room state and staged rollouts. Calls adds private browser voice/video rooms with a built-in media server and relay. The starter call layouts are design previews, not shipped templates.
- NovaTunnel, inbound Mail Hooks, redacted log streams, API and script guards, and app request policies add self-hosted tools for operating apps. Studio adds static releases with verified domains and web rules, opt-in real-user speed measurements, and opt-in S3 storage lifecycle rules.

## Downloads

Download the archive for your platform and verify it against `checksums.txt`. Back up your data before upgrading. The API and Studio IP firewall is off by default. Before enabling it, allow your admin and health-check networks.

## License

![Nova Inc. animated logo](https://raw.githubusercontent.com/segz7448/NASL/main/assets/nova-inc-logo.svg)

Licensed under the Nova All-purpose Software License (NASL), Version 1.0.

NASL 1.0 applies to NovaBase's original code. The downloads include the original notices for inherited code and third-party components.
