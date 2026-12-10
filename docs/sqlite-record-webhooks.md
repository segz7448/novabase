# Durable record webhooks on SQLite

On the base server, enabled app record hooks enqueue a delivery in the same
SQLite transaction as the record operation. When the transaction rolls back,
there is no delivery. This covers records saved or deleted through NOVABASE,
not raw SQL or system collections. An enabled matching hook's persisted body is
limited to 1 MiB; a job that cannot be saved fails the record operation. Code
that owns an explicit transaction must propagate the error and roll back.

The server uses the existing SQLite queue and retries after a failed response
or an expired worker lease. Inspect recent attempts in Agent Hooks or the
`_nb_hook_deliveries` collection and queued/dead counts in Queues. Pending
payloads are stored in the private job table. Treat database and backup access
as sensitive. Configure only destinations you control and trust.

Every attempt has the same `X-NovaBase-Delivery-Id` and event body. Validate
`X-NovaBase-Signature` over the exact body when a hook has a signing secret.
Deduplicate by delivery ID: a receiver can accept a request before the sender
records the acknowledgment, so delivery is not exactly once. Queued deliveries
stop if the hook is disabled or its destination changes; redirects are not
followed. Signing and optional headers use the hook's current configuration.
