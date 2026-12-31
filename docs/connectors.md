# Connectors

Open **Studio → Extend → Connectors** as a superuser. Set `NB_CONNECTORS_KEY` to a freshly generated random 32-byte key in hexadecimal, and restart NovaBase. Keep this key in your server's secret manager, outside `pb_data`, separate from backup archives. Keep a recoverable copy of the key: the encrypted settings in a restored database are useless without the original key. The server never returns saved credentials through Connector routes. Disconnecting removes the local configuration, but does not revoke the key at the provider or remove it from older backups. Revoke credentials at the provider when needed. To replace the encryption key, deactivate or disconnect the integrations, set the new key, restart, and reconnect each provider. Never put the key or provider credentials in a hook file or Git.

## Postmark

Use a Postmark Server API token from the server that should deliver mail. Set NovaBase's sender address to a verified sender signature or an address on a verified sending domain. Saving stores the credential; **Use for NovaBase mail** changes the routing of app email, including verification and password resets. Finish provider setup and use the existing mail settings test with an approved address before relying on app email. **Restore standard mail** returns delivery to the normal SMTP or sendmail settings. Requests that fail do not fall back automatically to another provider. **Run no-delivery test** uses Postmark's public test token and a fixed synthetic address. It checks the request against Postmark without delivering a message; it does not test your token, sender identity, or inbox delivery.

Sources: [Postmark Email API](https://postmarkapp.com/developer/api/email-api), [Postmark testing](https://postmarkapp.com/developer/user-guide/send-email-with-api).

## Resend

Only one provider can be active for NovaBase email. Saving the key does not select Resend; **Use for NovaBase mail** does. Verify a sending domain before sending to other people. Without a verified domain, Resend only accepts mail from `onboarding@resend.dev` to the address on your Resend account. A Sending access API key is enough. Attachments, inline images, CC, BCC and Reply-To are passed through. An accepted request does not prove inbox delivery, so send the mail settings test to an approved address before relying on it for sign-in, resets or verification.

Sources: [Resend Send Email API](https://resend.com/docs/api-reference/emails/send-email).

## Brevo, Sender and SendGrid

Only one provider can be active for NovaBase email. Saving credentials does not select that provider. After selecting a provider, test with an approved address before relying on it for sign-in, resets or verification. An API acceptance response does not prove inbox delivery.

- **Brevo:** Authenticate the sending domain. Brevo can rewrite unauthenticated sender addresses. Normal attachments are supported subject to Brevo's allowed file types. Inline attachments are not supported by this adapter. The no-delivery test uses Brevo's documented `X-Sib-Sandbox` option and your saved key.
- **Sender:** Use a verified transactional sending domain. Sender's transactional endpoint takes one recipient, so this adapter rejects requests with multiple recipients, CC, BCC or private file attachments rather than dropping fields or uploading your files. No direct SMS send endpoint is exposed by this adapter.
- **SendGrid:** Use a Mail Send API key with a verified sender. This adapter uses the standard API region. The no-delivery test uses SendGrid's sandbox flag and your saved key, and consumes no mail credits per the provider.

Sources: [Brevo Mail API](https://developers.brevo.com/reference/send-transac-email), [Brevo domain authentication troubleshooting](https://help.brevo.com/hc/en-us/articles/16045394674066-Troubleshooting-Domain-authentication), [Resend Mail API](https://resend.com/docs/api-reference/emails/send-email), [Sender transactional API](https://api.sender.net/transactional-campaigns/send-transactional/), [SendGrid sandbox mode](https://www.twilio.com/docs/sendgrid/for-developers/sending-email/sandbox-mode).

## Twilio sign-in codes

For real delivery, enter a Twilio Account SID, Auth Token, sending phone number in E.164 format, and the name or ID of one application auth collection. Only pre-enrolled numbers can receive codes. The superuser collection is not eligible. If the instance already configures its SMS provider through `NB_SMS_COLLECTION` and the Twilio environment variables, that existing route keeps priority. Remove those settings and restart before using the Studio configuration in its place. Real SMS can incur Twilio charges; required sender registrations and allowed destinations vary by account and country.

To test without delivery, use the separate **Twilio Test Credentials** and the magic From number `+15005550006`. The sandbox configuration never serves sign-in codes. [Twilio test credentials](https://www.twilio.com/docs/iam/test-credentials).
