# NovaBase Messaging

Open **Studio > Access > Messaging**. Use **Compose** to prepare a notification, **Campaigns** to see scheduled sends and their results, **Installations** to inspect or revoke registrations, **Connect an app** to download a client manifest, and **Transport setup** to check provider status. NovaBase owns the schedule, audiences, queue, receipts, and inbox. Optional native transport credentials stay on the server.

## Connect an app and download its public file

1. Set the application's public base URL under **Settings**. Use HTTPS in production. Localhost is allowed for development.
2. In **Connect an app**, give the app a name and stable app ID, choose Web, PWA, Android, or iOS, and select the app's NovaBase auth collection.
3. Download `novabase-messaging-<platform>.json` and add it to the client. It contains the NovaBase URL, messaging project/app ID, auth collection, registration/receipt paths, configured transport flags, and the VAPID **public** key. It is meant to ship with an app. It never contains your superuser token, VAPID private key, device tokens, or provider credentials.
4. Use the copyable setup snippet after the app user signs in and opts in. Web/PWA installs use the same-origin service worker. Android/iOS use their own local provider token or compatible distributor registration and then register with NovaBase. A public NovaBase manifest cannot grant notification permission, sign the user in, entitle an iOS app, or issue a device token. See [optional transports](native-notification-transports.md) for those platform prerequisites.

The API equivalents are `POST /api/novabase/push/apps` (superuser), `GET /api/novabase/push/apps`, and `GET /api/novabase/push/client-config?appId=APP_ID&platform=android`. The app ID was designed to help scope targeting, not to serve as an API credential. Registration still checks the app user's auth collection and the platform. Client registration passes the manifest's `appId` with the regular Web Push or native registration request.

## Review, target and schedule a campaign

- Enter the internal campaign name, title, body, optional HTTPS image, and click destination. Add a JSON object under custom data and set transport-specific keys if the client supports them. iOS remote attachments require an app Notification Service Extension. The message preview does not retrieve third-party image URLs into Studio.
- Choose one auth collection, an optional connected app, and one or more platforms. Target an exact user ID or installation ID, an opt-in application topic, or a record filter such as `verified = true` against that auth collection. For an app topic, the authenticated app can add/remove its own device's consent via `POST`/`DELETE /api/novabase/push/topics` with `{ "deviceId": "…", "topic": "orders" }`. Use topics for labels app users may opt into. Do not use topic membership as permission to access sensitive data.
- Choose now or a local scheduled time. NovaBase stores an absolute timestamp, calculates remaining TTL from the scheduled time, keeps scheduled campaigns through restart, and does not send campaigns after the dispatch window. `0` means immediate-only. Platform priority and the collapse key are transport hints. Browser icon/badge, Android channel/action and iOS sound/category are optional.
- Review the audience counts and timestamp before confirming. The server refuses a changed audience preview and caps each campaign at 500 installations. For a scheduled campaign it checks current eligibility again, only within the approved installation set. A topic opt-out is checked again before sending. New installations are not silently included. Cancel from campaign results while the campaign is still scheduled. Once queued, a provider send already in flight cannot be recalled.

For custom publisher tooling: use `POST /api/novabase/push/campaigns/preview`, pass the returned `audienceKey` plus `Idempotency-Key` to `POST /api/novabase/push/campaigns`, then read `GET /api/novabase/push/campaigns/{id}`. Studio lists recent campaigns; campaign results expose the linked per-installation delivery outcomes, not device tokens. Keep administrator API credentials off the client.

## Read delivery results

A scheduled campaign is a saved intent. A queued campaign has install-specific work in the SQLite outbox. The transport may accept it, reject it, or leave NovaBase unable to tell whether it reached that transport. An app may independently report receiving or opening it. Neither provider acceptance nor missing app telemetry says what was displayed on a locked screen. The [notification delivery guide](web-push.md) explains these states and backup pause controls.

The local test suite exercises a downloaded PWA config through authenticated installation registration, encrypted push and an app receipt. Android and iOS manifests register test installations and dispatch only to local provider fixtures. Chrome exercises the Studio composer, audience confirmation, campaign results, client file download, and default-off native status. Live provider and physical-device behavior must still be tested in a separate environment.
