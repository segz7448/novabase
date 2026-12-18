# Mail Hooks

Mail Hooks is an optional inbound SMTP listener in NovaBase. It accepts email for explicitly configured envelope recipients and queues one NovaFunction job per matching recipient. It does not send email or forward it to other SMTP servers. It works without a hosted mail API.

## Set up

Use a DNS domain or subdomain you control. If its existing MX already receives email, don't replace it for the whole domain just to test Mail Hooks. For a public deployment, create an MX record pointing to an A or AAAA record for your reachable SMTP listener, and accept inbound TCP port 25 on that host. Test the recipient, DNS, firewall, and TLS from another network before advertising the address. For a local test, bind to a high port and use a direct SMTP client instead of publishing an MX.

Set these environment variables for `novabase serve` (POSIX examples):

```sh
export NOVABASE_MAIL_LISTEN='127.0.0.1:2525'
export NOVABASE_MAIL_HOSTNAME='mx.example.net'
export NOVABASE_MAIL_ROUTES='[{"recipient":"support@example.net","function":"support_ticket"}]'
novabase serve
```

There is no listener if `NOVABASE_MAIL_LISTEN` is unset. The hostname is the SMTP greeting and STARTTLS certificate name. Routes are exact, case-folded envelope addresses; there is no catch-all. On Windows, set these in PowerShell or in the service environment. On [AGT](../deploy/agt/host-with-agt.md), configure the listener in your NovaBase deployment. On phone hosts, use a high port and arrange for public port 25 on an owned, reachable mail host to deliver traffic to that listener; an HTTP ingress cannot carry SMTP. Phone networks and some VPS providers do not allow public SMTP. NovaBase does not change those network policies.

For STARTTLS, configure `NOVABASE_MAIL_CERT` and `NOVABASE_MAIL_KEY` with a PEM certificate chain and key covering the SMTP hostname. Set `NOVABASE_MAIL_REQUIRE_TLS=true` to reject mail without STARTTLS. With that setting, senders unable to start TLS cannot deliver. Certificates and route changes take effect on restart. If STARTTLS is not configured, mail is accepted in cleartext over SMTP; use that only where appropriate.

## Write the NovaFunction

Store `support_ticket.js` where your NovaFunctions live, normally `pb_functions` next to the data directory:

```js
// @auth superuser
// @egress none
const m = ctx.body;
if (m.source !== "mail" || m.envelopeTo !== "support@example.net") {
  return { status: 400 };
}
// In a real app, save the support ticket here. Add a unique index on
// deliveryId and make the insert safe to replay.
return { status: 200 };
```

Mail Hooks invokes the named code as a system job. Keep `@auth superuser` so this code isn't also directly open as a web endpoint. By registering a route, you let an internet sender who reaches your listener trigger that function. Neither SMTP envelope sender nor message headers prove identity; `senderAuthenticated` is always false. Don't use mail content on its own to authorize an account or payment change, run code, fetch URLs, or disclose data. Treat HTML and attachments as untrusted and sanitize them before use. Attachment names are display data, not filesystem paths. SPF, DKIM, DMARC, antivirus, SMTP authentication and SMTPUTF8 are not implemented.

`ctx.body` includes `source`, stable `deliveryId`, `attempt`, `receivedAt`, `envelopeFrom`, `envelopeTo`, `senderAuthenticated`, `subject`, `messageId`, selected `headers`, decoded `text` and `html`, and `attachments` (`filename`, `contentType`, `contentId`, `size`, `dataBase64`). `rawBase64` carries the original message excluding SMTP framing. Unsupported MIME structure keeps the raw message and sets `parseWarning`.

## Delivery, limits and status

- Successful SMTP `250` acknowledges a SQLite transaction, not a completed function. Jobs retry with backoff, survive restarts and dead-letter after eight attempts. Throws, cancellations and non-2xx function return statuses count as failures. Use `deliveryId` as an idempotency key: a crash can happen between a function side effect and a queue acknowledgment.
- Exact repeats with the same envelope sender, same recipient and same message bytes dedupe while the job record is retained. Completed and failed jobs are eligible for cleanup after seven days. Pending backlog is not purged automatically. Changing a recipient's function doesn't give new code old messages: pending work only runs if its original mapping is still active.
- By default a message can be up to 256 KiB and the spool holds up to 1,000 jobs. `NOVABASE_MAIL_MAX_BYTES` can be set to 1 KiB to 512 KiB; `NOVABASE_MAIL_MAX_JOBS` to 8 to 10,000, subject to a combined raw storage cap of 512 MiB. MIME metadata and base64 add storage overhead. Sessions, recipients, rates and MIME parsing have additional hard limits. Temporary storage pressure returns `451` so normal senders can retry instead of losing an accepted message.
- `GET /api/novabase/mail-hooks/status` is superuser-only. It reports whether the listener is configured, its live bind address, STARTTLS settings, routes and job counts. Use **Studio → Extend → Tunnel and mail** for the same live status. The `_nb_jobs` system collection and standard job retry endpoint can inspect or replay jobs under `__nb_internal.mailhooks`; their contents include private inbound mail. Protect the data directory, backups and superuser credentials.

Linux integration test: build `./examples/base` and run `python3 examples/local-testing/mail_hooks_smoke.py /path/to/novabase` with OpenSSL available. The test never sends email to the internet.
