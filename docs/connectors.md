# Connectors

Open **Studio → Extend → Connectors** as a superuser. Set `NB_CONNECTORS_KEY` to a freshly generated random 32-byte key in hexadecimal, and restart NovaBase. Keep this key in your server's secret manager, outside `pb_data`, separate from backup archives. Keep a recoverable copy of the key: the encrypted settings in a restored database are useless without the original key. The server never returns saved credentials through Connector routes. Disconnecting removes the local configuration, but does not revoke the key at the provider or remove it from older backups. Revoke credentials at the provider when needed. To replace the encryption key, deactivate or disconnect the integrations, set the new key, restart, and reconnect each provider. Never put the key or provider credentials in a hook file or Git.

## Postmark

Use a Postmark Server API token from the server that should deliver mail. Set NovaBase's sender address to a verified sender signature or an address on a verified sending domain. Saving stores the credential; **Use for NovaBase mail** changes the routing of app email, including verification and password resets. Finish provider setup and use the existing mail settings test with an approved address before relying on app email. **Restore standard mail** returns delivery to the normal SMTP or sendmail settings. Requests that fail do not fall back automatically to another provider. **Run no-delivery test** uses Postmark's public test token and a fixed synthetic address. It checks the request against Postmark without delivering a message; it does not test your token, sender identity, or inbox delivery.

Sources: [Postmark Email API](https://postmarkapp.com/developer/api/email-api), [Postmark testing](https://postmarkapp.com/developer/user-guide/send-email-with-api).

## Resend

Only one provider can be active for NovaBase email. Saving the key does not select Resend; **Use for NovaBase mail** does. Verify a sending domain before sending to other people. Without a verified domain, Resend only accepts mail from `onboarding@resend.dev` to the address on your Resend account. A Sending access API key is enough. Attachments, inline images, CC, BCC and Reply-To are passed through. An accepted request does not prove inbox delivery, so send the mail settings test to an approved address before relying on it for sign-in, resets or verification. Studio also offers an optional simulator that submits one synthetic request to Resend's `delivered@resend.dev`. It counts against your quota and runs only after you confirm it.

Sources: [Resend Send Email API](https://resend.com/docs/api-reference/emails/send-email).

## Brevo, Sender and SendGrid

Only one provider can be active for NovaBase email. Saving credentials does not select that provider. After selecting a provider, test with an approved address before relying on it for sign-in, resets or verification. An API acceptance response does not prove inbox delivery.

- **Brevo:** Authenticate the sending domain. Brevo can rewrite unauthenticated sender addresses. Normal attachments are supported subject to Brevo's allowed file types. Inline attachments are not supported by this adapter. The no-delivery test uses Brevo's documented `X-Sib-Sandbox` option and your saved key.
- **Sender:** Use a verified transactional sending domain. Sender's transactional endpoint takes one recipient, so this adapter rejects requests with multiple recipients, CC, BCC or private file attachments rather than dropping fields or uploading your files. Direct SMS sending is not exposed. Optionally enter the ID of a preconfigured Sender workflow, then start it for a permitted contact by email from Studio or trusted server code. Sender can send SMS as a step in that workflow if your account and contact are configured for it. Starting the workflow can send real messages and use credits; the Studio asks you to confirm first.
- **SendGrid:** Use a Mail Send API key with a verified sender. This adapter uses the standard API region. The no-delivery test uses SendGrid's sandbox flag and your saved key, and consumes no mail credits per the provider.

Sources: [Brevo Mail API](https://developers.brevo.com/reference/send-transac-email), [Brevo domain authentication troubleshooting](https://help.brevo.com/hc/en-us/articles/16045394674066-Troubleshooting-Domain-authentication), [Resend Mail API](https://resend.com/docs/api-reference/emails/send-email), [Sender transactional API](https://api.sender.net/transactional-campaigns/send-transactional/), [SendGrid sandbox mode](https://www.twilio.com/docs/sendgrid/for-developers/sending-email/sandbox-mode).

## Twilio sign-in codes

For real delivery, enter a Twilio Account SID, Auth Token, sending phone number in E.164 format, and the name or ID of one application auth collection. Only pre-enrolled numbers can receive codes. The superuser collection is not eligible. If the instance already configures its SMS provider through `NB_SMS_COLLECTION` and the Twilio environment variables, that existing route keeps priority. Remove those settings and restart before using the Studio configuration in its place. Real SMS can incur Twilio charges; required sender registrations and allowed destinations vary by account and country.

To test without delivery, use the separate **Twilio Test Credentials** and the magic From number `+15005550006`. The sandbox configuration never serves sign-in codes. Twilio's new console can no longer create test credentials; ones created in the legacy console still work, otherwise use a Twilio trial account. [Twilio test credentials](https://www.twilio.com/docs/iam/test-credentials).

## Google Drive backup

Create your own Google Cloud OAuth client of type **TVs and Limited Input devices**, enable the Drive API, and configure Google's consent screen. In Studio, enter the client ID and secret, open Google's device verification page, and approve the one-time code. NovaBase requests only `drive.file`, not all of Drive. A Google OAuth project in Testing can issue short-lived refresh grants, so check its publishing status before relying on scheduled copies. NovaBase will copy each newly created backup to your Drive as a private ZIP and check the provider's size and SHA-256 response. It leaves local or S3 backup storage and its retention policy in place. Drive copies are retained until you remove them in Drive; local retention does not delete copies. Studio shows whether the last copy finished. If copying fails, the primary backup remains intact; check Drive credentials and quota, then create another backup. Disconnecting stops new copies and removes the local credentials. To revoke the grant itself, remove the app from your Google account connections.

Sources: [Google limited-input OAuth](https://developers.google.com/identity/protocols/oauth2/limited-input-device) and [Drive resumable uploads](https://developers.google.com/workspace/drive/api/guides/manage-uploads).

## Hosted checkout: Stripe, Paystack and Flutterwave

These adapters create one-time hosted payment links and reconcile payment from the provider. They never accept card numbers, and loading or returning from checkout does not mark an order paid. Configure test-mode provider keys first and use the provider's official test method. Production transactions can incur fees; supported countries, currencies and payment methods depend on the provider account. Stripe recurring subscriptions, refunds, partial payment, invoices and payout management are not included.

Set a fixed HTTPS return page and set the exact webhook URL shown in Studio at the provider. Configure Stripe's endpoint signing secret, Paystack's signing secret if enabled (otherwise the legacy API-key signature), or Flutterwave's v3 webhook secret hash. Use a public HTTPS address for webhook delivery. Admins can also recheck a checkout in Studio. NovaBase uses the webhook as a notification, retrieves the payment server-to-server, and checks the provider, reference, amount, currency and configured test/live mode before recording a paid status. Test-mode payments never mark a live application order paid. Store your provider keys in the connector, not in browser or mobile SDK code.

The Studio's checkout form takes **minor units** (1299 means 12.99 USD) and an internal order reference. Only superusers or trusted server code may create a checkout. Go applications can pass an optional `OrderBinding` to `connectors.CreatePayment` to atomically mark a Boolean field in an order collection. Use a whole-number amount field in minor units and a text currency field. NovaBase checks both fields again at settlement. If the order changed or disappeared, the verified payment stays in the ledger with `review_order`; review and reconcile it without asking the customer to pay again. Protect the paid field and any order or fulfillment routes with your application's rules. Checkout references, keys and return URLs are not a replacement for application authorization. Use `connectors.FindPayment` only after checking that the caller owns the order.

One checkout is allowed per order per mode, even across providers. If creating it returns an ambiguous provider timeout, look up the shown reference in the provider account before proceeding. Do not use a second order reference to charge an existing order. Provider references that need human reconciliation remain in the ledger.

Sources: [Stripe Checkout API](https://docs.stripe.com/api/checkout/sessions/create), [Stripe fulfillment and webhooks](https://docs.stripe.com/checkout/fulfillment), [Paystack Transaction API](https://paystack.com/docs/api/transaction/), [Paystack webhooks](https://paystack.com/docs/payments/webhooks/), [Flutterwave checkout](https://developer.flutterwave.com/api/charge/standard), [Flutterwave v3 webhooks](https://developer.flutterwave.com/docs/webhooks).

## Telegram alerts

Create a bot, start it in your private test chat or add it to a group you manage, and enter the numeric chat ID. NovaBase checks the chat with Telegram before saving. The test button sends a real, fixed message to that configured chat. Keep the bot token out of URLs you share and logs. Never select a chat you don't intend to receive the contents of your alerts. Use a dedicated bot if the same account also runs other workflows.

From trusted local NovaBase JavaScript hooks or jobs, call `$connectors.sendTelegram("Your alert text")`. In Go plugins, call `connectors.SendTelegram(ctx, app, text)` after the underlying operation commits or from a job. These functions send plaintext to the configured chat, do not accept arbitrary destinations and do not include request data unless you supply it. Design your job's retries with delivery in mind: a timeout is not proof that Telegram did not accept the message. A configured connector does not automatically forward server logs or records.

Source: [Telegram Bot API](https://core.telegram.org/bots/api).

Source: [Sender workflow start](https://api.sender.net/workflows/start/) and [Resend test email quotas](https://resend.com/docs/dashboard/emails/send-test-emails).
