# Post-quantum backups

Optional and off by default.

## Seal to a public key

The server gets only a public key. It can write backups that it cannot open,
so someone who takes over the server cannot read older backups copied from it.

```sh
novabase encryption keygen-recipient /offline/owner     # owner and owner.pub
export NOVABASE_BACKUP_ENCRYPTION=aes-256-gcm
export NOVABASE_BACKUP_RECIPIENT=/secure/owner.pub
```

Keep `owner` (the private key) away from the server. To open a backup, or to
restore on a server, name it in `NOVABASE_BACKUP_KEY_FILE`:

```sh
NOVABASE_BACKUP_KEY_FILE=/offline/owner novabase encryption decrypt backup.zip opened.zip
```

**Without the private key the backups cannot be opened by anyone.** Each data
key is protected with HPKE using a hybrid of ML-KEM and an elliptic curve:
`mlkem768-x25519` (default), `mlkem768-p256` or `mlkem1024-p384`.

## Sign backups

```sh
novabase encryption keygen-signing /secure/sign         # sign and sign.pub
export NOVABASE_BACKUP_SIGN_KEY=/secure/sign
export NOVABASE_BACKUP_VERIFY_KEY=/secure/sign.pub
```

Schemes: `ml-dsa-65` (default), `ml-dsa-87`, `slh-dsa-sha2-128s` (hash based;
signing is slower). With `NOVABASE_BACKUP_VERIFY_KEY` set, a restore refuses a
backup that is unsigned, changed, shortened or signed by another key, and
leaves the data untouched. List several public keys to rotate. Without it,
signed backups are restored unchecked. A signed backup is no longer a plain
zip; `novabase encryption decrypt` removes the signature.

A signature shows who made a file, not that it is the newest one: an older
signed backup still verifies.

## Connections

NovaBase leaves the TLS key exchange to Go's defaults, which use the
X25519 + ML-KEM-768 hybrid with clients that support it. This covers
connections NovaBase terminates itself; a proxy in front decides its own.
Certificates and login tokens still use classical signatures.

## Scope

Recipient keys and signatures apply to backups. A recipient private key can
also be listed as a key file for [file encryption](file-encryption.md), where
the server needs both halves. The implementations come from the Go standard
library and, for SLH-DSA, Cloudflare's CIRCL. NovaBase has not had an
independent cryptography audit.
