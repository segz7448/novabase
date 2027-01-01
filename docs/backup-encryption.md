# Backup encryption

Off by default. Backups are plain zip files until you choose otherwise.

```sh
novabase encryption keygen /secure/backup.key      # outside the data directory
export NOVABASE_BACKUP_ENCRYPTION=aes-256-gcm
export NOVABASE_BACKUP_KEY_FILE=/secure/backup.key
novabase serve
```

**Keep a copy of the key somewhere safe.** Without it an encrypted backup
cannot be opened by anyone, including you.

## Choices

| Value | Notes |
| --- | --- |
| `aes-256-gcm` | The usual standard. Fast where the processor has AES instructions |
| `xchacha20-poly1305` | Steady speed on processors without AES instructions |
| `aegis-256` | [RFC 10032](https://www.rfc-editor.org/rfc/rfc10032.html). The fastest in our test, and refused on processors without AES instructions |

Each file records its algorithm and key identifier, so you can change the
choice at any time and older backups still restore. The name stays `.zip`;
`novabase encryption info <file>` shows what a file is.

## Rotating a key

List the new key first and keep the old one after it:

```sh
export NOVABASE_BACKUP_KEY_FILE=/secure/new.key,/secure/backup.key
```

New backups use the first key; any listed key opens old ones. To turn
encryption off but still restore old backups, unset
`NOVABASE_BACKUP_ENCRYPTION` and keep the key file variable.

## Restore

Restore through the dashboard or API as usual, with the key configured. The
whole file is decrypted and checked before anything is replaced; a missing or
wrong key, a changed byte or a shortened file leaves the data untouched and the
reason goes to the server log. Outside a running server:

```sh
NOVABASE_BACKUP_KEY_FILE=/secure/backup.key novabase encryption decrypt nb_backup.zip opened.zip
```

## What is and is not covered

- Covered: backups made by the dashboard, the API and the backup schedule,
  including copies sent to S3 or other storage afterwards. The archive is
  encrypted as it is written.
- Not covered: the live database and its write-ahead log, uploaded files (see
  [file encryption](file-encryption.md)), point-in-time recovery archives and recovery rescue snapshots. While a backup
  is being built, temporary database copies sit unencrypted inside the data
  directory, like the live database.
- The file size and its name are visible.
- A server that is told to encrypt but cannot (unknown algorithm, missing or
  readable-by-others key file, key inside the data directory) does not start.

The key can also stay in an [external key manager](external-keys.md).

Backups can also be sealed to a public key and signed: see [post-quantum backups](post-quantum.md).
