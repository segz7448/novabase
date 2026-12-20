# Field-level encryption

Configured text fields store authenticated AES-256-GCM ciphertext in SQLite. The normal record APIs still return plaintext to authorized callers. The database copy alone does not have the key. SQLite guards reject unprotected writes to configured columns even when a caller uses a direct SQL write instead of the normal record model. Trusted schema administrators can still change SQLite schema or remove triggers; the database is not isolated from administrators who can run arbitrary SQL or server code.

## Setup

Set `NB_CRYPT_KEY` to a random 32-byte key encoded as 64 hexadecimal characters. The existing `NB_SECRETS_KEY` fallback and legacy passphrase decoding remain for compatibility. If using either on an existing database, keep the exact existing key for migration. Do not replace the key without a separately verified rekey and rollback plan.

In **Studio > Access > Field encryption**, add a rule for a non-system text, email, URL or editor field that is not in a view. The same operations are available to superusers:

- `PUT /api/novabase/crypt/rules` with the collection and field encrypts the full existing column and installs the rule and write guards in one transaction. This can take a maintenance window on large collections.
- `GET /api/novabase/crypt/rules` lists rules and whether a key is set.
- `DELETE /api/novabase/crypt/rules` with the collection and field explicitly removes protection and restores plaintext. A failure to authenticate any row rolls the whole operation back. Built-in system-field rules cannot be removed through this API.

Protected values are bound to the collection, field, and record ID. Empty values may remain empty. A field's original name and type are retained while protection is active. Do not use these fields in filters, sort keys, uniqueness constraints or tenant access rules; those operations see only ciphertext. The built-in full-text index drops its old copy and reindexes other fields. Built-in revisions, drafts and record-webhook payloads omit protected fields. Separately inspect any custom views, listeners, extensions or external stores that copy the data.

## Upgrades

The first startup with this version upgrades existing rules and rows, including plaintext left behind by earlier write paths. It stops if a legacy ciphertext cannot be authenticated or the old rule no longer matches the schema. Don't discard the value, regenerate its key, or retry over live data blindly. Take a verified private backup and test migration and restore on a copy. The migration is not an erasure guarantee: old backups, exports, drafts/revisions, durable webhook jobs, archived audit copies, SQLite WAL and freed pages may contain historical plaintext. Treat them as sensitive until they have been reviewed and handled through an approved retention plan.
