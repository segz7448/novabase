# Connectors

Open **Studio → Extend → Connectors** as a superuser. Set `NB_CONNECTORS_KEY` to a freshly generated random 32-byte key in hexadecimal, and restart NovaBase. Keep this key in your server's secret manager, outside `pb_data`, separate from backup archives. Keep a recoverable copy of the key: the encrypted settings in a restored database are useless without the original key. The server never returns saved credentials through Connector routes. Disconnecting removes the local configuration, but does not revoke the key at the provider or remove it from older backups. Revoke credentials at the provider when needed. To replace the encryption key, deactivate or disconnect the integrations, set the new key, restart, and reconnect each provider. Never put the key or provider credentials in a hook file or Git.

## Postmark

Use a Postmark Server API token from the server that should deliver mail. Set NovaBase's sender address to a verified sender signature or an address on a verified sending domain. Saving stores the credential; **Use for NovaBase mail** changes the routing of app email, including verification and password resets. Finish provider setup and use the existing mail settings test with an approved address before relying on app email. **Restore standard mail** returns delivery to the normal SMTP or sendmail settings. Requests that fail do not fall back automatically to another provider. **Run no-delivery test** uses Postmark's public test token and a fixed synthetic address. It checks the request against Postmark without delivering a message; it does not test your token, sender identity, or inbox delivery.

Sources: [Postmark Email API](https://postmarkapp.com/developer/api/email-api), [Postmark testing](https://postmarkapp.com/developer/user-guide/send-email-with-api).

## Resend

Only one provider can be active for NovaBase email. Saving the key does not select Resend; **Use for NovaBase mail** does. Verify a sending domain before sending to other people. Without a verified domain, Resend only accepts mail from `onboarding@resend.dev` to the address on your Resend account. A Sending access API key is enough. Attachments, inline images, CC, BCC and Reply-To are passed through. An accepted request does not prove inbox delivery, so send the mail settings test to an approved address before relying on it for sign-in, resets or verification.

Sources: [Resend Send Email API](https://resend.com/docs/api-reference/emails/send-email).
