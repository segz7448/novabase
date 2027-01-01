# Owner recovery

When an existing deployment cannot pass startup checks, NovaBase serves a separate recovery screen at `/_/recovery` instead of starting the application. Studio, normal sign-in and application routes stay off. The screen explains the fault; it shows database counts and a detailed repair plan only after checking owner proof.

## Prepare while the deployment is healthy

On the bundled binary, the first local `superuser create` or `superuser upsert` provisions an owner recovery kit and prints its directory. For an existing healthy deployment without a kit, run:

```sh
novabase recovery setup /private/off-deployment/owner-kit --dir ./pb_data
novabase recovery test --signed-file /private/off-deployment/owner-kit/nova-recovery.json --dir ./pb_data
novabase health --dir ./pb_data
```

The parent of the kit directory must exist. Keep both `recovery-code.txt` and `nova-recovery.json` in private storage away from the deployment. Either one can authorize repair, so never put them in tickets, logs, command arguments, or chat. Use `--code-file` or `--signed-file` to pass a file path rather than the secret itself. `novabase recovery` shows whether there is a kit and when proof was last tested. To replace a kit, run `novabase recovery rotate NEW_DIRECTORY --signed-file OLD_PROOF_FILE`, test the new kit, then take and verify a fresh backup. A restored database carries the kit binding from when it was copied; an older backup may still require the older kit.

The kit authorizes repair. It does not decrypt lost settings, files, or application data. Keep an independent private backup of the configured encryption and signing keys, including `NB_CRYPT_KEY` (or the existing `NB_SECRETS_KEY` fallback), `NB_AUDIT_KEY`, any key named by `--encryptionEnv`, and the `.nb-recovery-keys` directory if present. Keep uploaded files and remote objects backed up separately.

In the Docker image the service account has no home directory, so the automatic kit from `superuser create` may not be written. Run `recovery setup /tmp/owner-kit --dir /pb_data` inside the container, copy the directory to private storage, then delete the copy in the container.

## Recover an existing deployment

1. Open `/_/recovery` on NovaBase's own HTTPS listener or through a direct loopback connection. For a server behind an HTTPS-terminating proxy, use the local CLI or forward a direct loopback connection to the host; do not submit a proof secret to an untrusted intermediary.
2. Enter the recovery code or provide the signed file. Read the exact proposed changes and confirm only if they match the intended repair. NovaBase first creates a rescue snapshot; if the checkpoint cannot be verified, the repair does not proceed.
3. Review the results and use **Restart NovaBase** or restart through your deployment controls. Run `novabase health --dir ./pb_data` and check `/api/health` after startup. Verify your original superuser sign-in and read representative records.
4. If settings were reset, review mail, object storage, backup scheduling, trusted proxies, and superuser IP restrictions. Recovery defaults restrict superuser sign-in to loopback and enable rate limits. Restore your intended settings before exposing the service again.

For headless use, stop the NovaBase process and run `novabase recovery --dir ./pb_data` to read the exact plan and its identifier. Apply that plan with `novabase recovery repair --dir ./pb_data --confirm-plan PLAN_ID --signed-file PROOF_FILE`, then start NovaBase normally. Keep the same data path, `--encryptionEnv` configuration, and rescue-directory setting for each command.

Repair keeps application collections, records, and superusers. When unreadable audit values are quarantined, their identifiers and available hashes are retained, the full old chain stays in the rescue snapshot, and a new signed chain links to the quarantine report. The former chain and the new chain are not presented as continuous. NovaBase does not replace a missing field encryption key if protected application records or hook secrets depend on it. Recover that key or use a verified backup and its keys. A damaged SQLite database also requires a verified restore.

## Snapshots and backup proof

Rescue snapshots default to a private sibling named `.<data-dir-name>-rescue`. When nothing can be created beside the data directory, as with a non-root container volume at `/pb_data`, they go to `.nb-rescue` inside it. That folder is left out of portable backups, but it shares the fate of the volume, so set `NOVABASE_RESCUE_DIR` or copy snapshots off if you need them to survive its loss. Set `NOVABASE_RESCUE_DIR` to an absolute private location outside the deployment on a volume that survives redeployments; its parent must already exist. On Windows, restrict filesystem access with the deployment account's directory ACLs. Snapshots contain consistent SQLite copies of the available databases, the settings state as stored, version and time, database SHA-256 checksums, and a local storage metadata manifest. They are not automatically removed. They do not carry key files, uploaded file bytes, or a remote object inventory. Keep enough space for a new snapshot before upgrades, migrations, and recovery, and make regular portable backups separately.

To recover into an empty deployment directory, use `novabase recovery restore-snapshot SNAPSHOT_ID --dir ./pb_data --signed-file PROOF_FILE` with the same `NOVABASE_RESCUE_DIR` that contains the snapshot. The proof must match that copy. Restore keys and files separately, then check health. The folder must be empty apart from `.nb-rescue`. This command refuses to overwrite an existing database. For a portable backup ZIP, see [isolated backup verification](sqlite-recovery.md#verify-a-backup-with-an-isolated-restore).

## AGT deployment view

Read `GET /api/novabase/recovery/status` on the running NovaBase deployment. `200` with `state: "healthy"` is normal. An HTTP `503` body with `state: "recovery_needed"` or `"restart_required"` should be shown as that state, not a generic starting state. Use the response's `reason`, `snapshotAvailable`, and same-deployment `recoveryUrl` (`/_/recovery`). The snapshot flag means a rescue snapshot is present, not a guarantee that its files still pass verification. Do not treat a missing response or an unrelated proxy error as the recovery contract. The AGT view itself is configured outside NovaBase.

AGT approval is optional. Pin its Ed25519 public key with `novabase recovery trust-agt PUBLIC_KEY_FILE --signed-file PROOF_FILE`; the public key file is unpadded base64url. `novabase recovery challenge` returns the current non-secret kit and plan identifiers for a repair. After verified owner approval, AGT supplies JSON with `version: 1`, `kind: "agt-owner-approval"`, the exact `kit` and `plan`, `token` (32 lowercase hex characters from 16 random bytes), `expires` (UTC Unix seconds, no more than five minutes in the future), and `signature` (standard base64 for the Ed25519 signature bytes). Sign the UTF-8 lines below, in order, joined by one LF and with no trailing LF. Submit the approval through the signed-proof file input or `--signed-file`. NovaBase checks the pinned key, approval lifetime, and exact plan, and records the token when repair commits.

```text
NovaBase owner proof v1
agt-owner-approval
<kit>
<token>
<plan>
<expires as decimal seconds>
```

## Startup checks

Every start runs the full SQLite integrity check on `data.db` before serving. The
request log database, `auxiliary.db`, only has to open; `serve` checks it in full
in the background so that restarts do not slow down as logs grow. If it is
damaged, NovaBase prints a warning, records an error and keeps serving. The
`recovery` health and status commands still check both databases in full.
