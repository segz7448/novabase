# Passwordless sign-in

Passwordless methods are off until an operator opts in. Neither is available for superusers; normal collection auth rules and configured MFA still apply. These methods sign in existing accounts and do not create accounts. Provider services and delivery are not required for a local NOVABASE instance.

## Email magic link

Set `NB_MAGIC_COLLECTION` to the selected auth collection and `NB_MAGIC_REDIRECT` to a fixed HTTPS page in your application (HTTP is permitted only on loopback). Configure the existing NOVABASE mail transport. The email contains a one-time link valid for ten minutes. Only a previously verified account is eligible.

`POST /api/novabase/passwordless/COLLECTION/magic/request` takes `{"address":"member@example.test"}`. The callback receives the values `challengeId`, `secret`, and `collection` in the URL fragment. The application should remove the fragment from browser history as soon as it reads it, keep the values in memory, and offer a confirmation button. After confirmation, POST `challengeId` and `secret` to `/api/novabase/passwordless/COLLECTION/magic/verify` for a standard NOVABASE auth response. Never forward the secret or store it in logs, query parameters, or analytics. A link preview does not consume the challenge because only a POST to the verify API does.

## SMS phone login

Set `NB_SMS_COLLECTION`, `NB_TWILIO_ACCOUNT_SID`, `NB_TWILIO_AUTH_TOKEN`, and `NB_TWILIO_FROM` (E.164). The final three values belong to your Twilio account; SMS can incur provider charges. NOVABASE accepts other SMS providers through the Go `SMSSender` interface. No one can enroll their own phone with a public claim: before enabling phone login, an administrator must confirm ownership independently and create an `_nb_phone_identities` record with `phone` in E.164 format, the auth collection ID, and the account record ID. Reconfirm number ownership at changes and remove access when a number changes hands. SMS by itself is not phishing-resistant.

`POST /api/novabase/passwordless/COLLECTION/sms/request` takes `{"address":"+12025550100"}` and returns a `challengeId`. POST `challengeId`, `secret` (the six-digit SMS code), and `phone` to `/api/novabase/passwordless/COLLECTION/sms/verify` within five minutes. A verified challenge works once. Requests have per-IP throttles, one delivery per account per minute, a server-wide SMS budget of 50 attempts per ten minutes, and five code checks per challenge. Treat both known and unknown identities as a generic response in your UI. If using a reverse proxy, configure its trusted IP headers as appropriate.

## Slack sign-in

Slack is an OAuth2 provider choice in an auth collection. Enter your Slack app's client ID and secret and register its redirect URI with Slack. The normal NOVABASE OAuth2 client flow uses the server-generated authorization URL and verifier. Retain and compare `state` in the client; include the original `codeVerifier` in the exchange. NOVABASE pins Slack's issuer, validates the ID token signature and audience, checks the verifier-bound nonce, and compares the UserInfo subject. The provider integration is covered with a signed local fixture, not a live Slack app configuration. See [Sign in with Slack](https://docs.slack.dev/authentication/sign-in-with-slack/).
