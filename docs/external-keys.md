# External key managers

Optional. Instead of a key file, a key held by a key manager can protect
[backups](backup-encryption.md) and [files](file-encryption.md). Each file
still has its own data key; the manager only wraps and unwraps that key and
never sees the content.

```sh
export NOVABASE_FILE_ENCRYPTION=aes-256-gcm
export NOVABASE_FILE_KMS_KEY=vault://transit/novabase
export NOVABASE_BACKUP_ENCRYPTION=aes-256-gcm
export NOVABASE_BACKUP_KMS_KEY=vault://transit/novabase
```

| Key | Form | Settings read from the environment |
| --- | --- | --- |
| HashiCorp Vault transit | `vault://<mount>/<key>` | `VAULT_ADDR`, `VAULT_TOKEN` or `VAULT_TOKEN_FILE`, `VAULT_NAMESPACE` |
| AWS KMS | `aws-kms://<key or alias ARN>` | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `AWS_ENDPOINT_URL_KMS` |
| Google Cloud KMS | `gcp-kms://projects/<p>/locations/<l>/keyRings/<r>/cryptoKeys/<k>` | `GOOGLE_APPLICATION_CREDENTIALS` (a service account file) |
| Azure Key Vault | `azure-kv://<vault>.vault.azure.net/keys/<name>` (RSA key) | `AZURE_TENANT_ID`, `AZURE_CLIENT_ID`, `AZURE_CLIENT_SECRET`, `AZURE_AUTHORITY_HOST` |

Machine roles and workload identity are not supported yet.

## Rotating and moving

List several keys separated by commas. The first protects new files, and all of
them open old ones. To move from a key file to a manager, keep
`..._KEY_FILE` set and add `..._KMS_KEY`. A file can only select among the keys
you configured; it cannot send the server to another address.

## Cost and outages

- The manager is called once for each file written, and once when a file is
  first read. Opened data keys stay in memory for five minutes. Managers may
  charge per call.
- A server that is told to encrypt checks the manager at startup and does not
  start if that fails.
- While the manager is unreachable, new uploads and backups fail and files
  under its keys cannot be downloaded. Nothing is written in the clear.
- **If the manager's key is deleted, what it protected cannot be recovered.**

## How far this is tested

Vault's transit calls were run against a real Vault 2.2.3 server. AWS, Google
and Azure were tested against local stand-ins that follow their request shapes,
and the AWS request signature matches AWS's own SDK. None of the three cloud
services has been called for real.
