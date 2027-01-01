# File encryption

Off by default. Uploaded files are stored as they are until you choose otherwise.

```sh
novabase encryption keygen /secure/files.key       # outside the data directory
export NOVABASE_FILE_ENCRYPTION=aes-256-gcm        # or xchacha20-poly1305, aegis-256
export NOVABASE_FILE_KEY_FILE=/secure/files.key
novabase serve
```

**Keep a copy of the key somewhere safe.** Files encrypted with a lost key are
lost. The choices and key rotation work as for
[backup encryption](backup-encryption.md): list a new key first and keep old
ones after it.

Uploads, downloads, range requests, thumbnails and file history work as before,
on local storage and through the S3 storage setting. Each file is encrypted
before it leaves the server.

## Files that already exist

Turning encryption on affects new files only. Older files stay as they are and
stay readable. To turn it off again, unset `NOVABASE_FILE_ENCRYPTION` and
**keep `NOVABASE_FILE_KEY_FILE`**: encrypted files stay readable. Without the
key variable the server hands out the stored encrypted bytes.

## What to know

- Names, sizes, content types and storage metadata stay visible.
- A changed or shortened file is not delivered as the content: the download
  fails or stops early. Someone who can write to the storage can still swap one
  encrypted file for another, remove files, or put back a plain one.
- Not covered: the database, partial resumable uploads still in progress, the
  built-in S3 compatible gateway's own buckets, and files that custom scripts
  write outside the app's storage.
- On S3 storage each read costs extra requests to look at the file header.
- Tested on local storage; the S3 path shares the same code but was not run
  against a live bucket.
- Backups carry the files as stored, so keep the file key with your restore plan.

The key can also stay in an [external key manager](external-keys.md).
