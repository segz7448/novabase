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
