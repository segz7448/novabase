# S3-compatible storage endpoint

NovaBase answers the S3 protocol, so the AWS CLI, rclone, and every S3 SDK can use it as object storage with no external storage account: point any S3 tool at the NovaBase server and it works. Objects live in the data directory under `s3/` and are covered by ordinary backups. Buckets, objects, in-flight multipart uploads and access keys are indexed in the primary SQLite database.

Open **Studio > Access > S3 endpoint** to create access keys and see buckets and usage.

## Connecting a tool

Create an access key in Studio (the secret is shown once, at creation). Then configure any S3 tool:

- **Endpoint**: `https://your-server/api/novabase/s3`
- **Region**: any value (`us-east-1` is the common default)
- **Addressing style**: path (`bucket/key` in the URL, not virtual-host)
- **Auth**: Signature Version 4 with the access key and secret

AWS CLI example:

```sh
aws s3 ls --endpoint-url https://your-server/api/novabase/s3
aws s3 cp file.bin s3://backups/ --endpoint-url https://your-server/api/novabase/s3
```

rclone config: `type = s3`, `provider = Other`, `endpoint = https://your-server/api/novabase/s3`, the access key and secret.

## Supported operations

- `ListBuckets`, `CreateBucket`, `DeleteBucket` (only when empty)
- `PutObject`, `GetObject` (including single `Range` reads with 206 responses), `HeadObject`, `DeleteObject`
- `ListObjectsV2` with `prefix`, `max-keys` (up to 1000) and continuation tokens
- Multipart uploads: create, upload part, complete (with the composite `-N` ETag), abort

Requests authenticate with Signature Version 4 in the `Authorization` header against a created key; a wrong signature, unknown key, or a request older than 15 minutes is rejected with `SignatureDoesNotMatch`. Presigned query-string URLs are not supported. Object names reject `..` path traversal. Deleting a key revokes its tools immediately.

## Admin API

All superuser-only, under `/api/novabase/s3-admin`:

- `POST /keys` with `{"name":"backup-server"}` creates a key and returns `accessKey` and `secretKey` exactly once. Only the access key is listed afterwards.
- `GET /keys` lists keys (never secrets); `DELETE /keys/{id}` revokes one.
- `GET /buckets` lists buckets with object counts and byte totals.

## Lifecycle rules

In **Studio > Access > Storage lifecycle**, save one rule per built-in S3
bucket and literal, case-sensitive key prefix. An empty prefix matches the whole
bucket. Rules are paused unless enabled; enabling one allows permanent deletion.
Preview a proposed rule before enabling it, or preview all enabled rules without
writing anything. These rules apply to this server's built-in S3 object store,
not NovaBase record files, an external storage destination, or old backups.

- Object expiry is measured from the last successful write or overwrite.
- Multipart inactivity is measured from initiation or the last successfully
  recorded part, whichever is newer. Cleanup frees those parts; completed uploads
  are ordinary objects and use the object age instead.
- Ages are in 24-hour days, from 1 to 3,650. `0` turns that action off. Overlapping
  rules are additive: an object or upload is eligible if **any** enabled rule matches.
  Rules apply by bucket name, including if a bucket is deleted and recreated.
- Scheduled runs occur every 10 minutes while NovaBase is running. Each run
  processes up to 50 objects and 50 uploads per enabled rule. The preview estimates
  that batch from metadata; files that cannot safely be removed are skipped and
  reported. Repeated sweeps continue draining the backlog. Never share a live
  NovaBase data directory between server processes.
- These rules are opt-in on an existing database and do not retroactively create
  backups or soft-delete versions. Preview before enabling; keep a backup if the
  data cannot be replaced.

The superuser-only JSON API is under `/api/novabase/s3-admin/lifecycle`: `GET
/rules`, `PUT /rules` with `bucket`, `prefix`, `expireDays`, `inactiveDays`, and
`enabled`, `DELETE /rules/{id}`, `GET /preview` for enabled rules, `POST /preview`
with a proposed rule, and `POST /sweep` with `{"confirm":true}`. Preview and sweep
return `objects`, `uploads`, `failed`, and `more`. There is a 64-rule limit.
