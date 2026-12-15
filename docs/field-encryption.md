# Field-level encryption

Chosen text fields store AES-256-GCM ciphertext in SQLite, and decrypt transparently on API reads for anyone allowed to view the record. A copied database file, backup or replica shows only scrambled text. This matches Supabase Vault / Appwrite encrypted columns, with the key held outside the database.

Open **Studio > Access > Field encryption**.

## Setup

Set `NB_CRYPT_KEY` on the server (64 hex characters, or a passphrase of at least 16 characters; falls back to `NB_SECRETS_KEY`). The key never touches the database; losing it makes stored ciphertext unrecoverable.

Then add a rule per field, in Studio or via the API:

- `PUT /api/novabase/crypt/rules` with `{"collection":"patients","field":"notes"}` (superuser). The field must be a text, email, url or editor field. Adding a rule encrypts the existing rows (up to 10,000) and reports how many.
- `GET /api/novabase/crypt/rules` lists rules and whether the key is set.
- `DELETE /api/novabase/crypt/rules` with the same body removes a rule and restores stored values to plaintext. Values encrypted under a different key are left untouched.

## Behavior

- Creates and updates write ciphertext; API responses, record views and lists show plaintext again.
- Each ciphertext is bound to its collection and field as authenticated data: moving it to another field fails to decrypt.
- Empty values stay empty; already-encrypted values are never double-encrypted.
- Filtering, sorting and full-text search do not work on encrypted fields (the database only sees ciphertext), and unique constraints apply to the ciphertext. Encrypt fields you read whole, not fields you query by.
- Without the key, writes to a ruled field fail loudly instead of storing plaintext.
