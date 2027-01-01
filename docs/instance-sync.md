# Instance sync (Turbo Engine X100)

This opt-in feature syncs an agreed projection of ordinary base collections
between **two** independently hosted NovaBase instances. Both accept local
writes while disconnected. They exchange authenticated, acknowledged windows
on reconnect. It is not a whole-server backup or a client-device sync API.

## Enroll both peers

1. Stop writes. Make a consistent starting copy of the selected records and
   any local attachments on each instance. Use independent storage and stable
   collection IDs; both schemas and selected values must match. Preserve the
   original backups. Do not enroll a live workload still changing its storage.
2. Enable [change data capture](change-data-capture.md) for the selected
   collections. Prepare one JSON config per instance. Use distinct node IDs and
   fresh epochs (16-100 ASCII letters, digits, `_` or `-`); the other instance
   must list these as its `peer` and `peerEpoch`. Set one `slot` to `0` and one to
   `1`. Use two independent randomly generated URL-safe credentials (at least 43
   characters) in environment variables, one per direction. A node's outbound
   value must match its peer's inbound value. The config contains variable
   names, not credentials.
3. With `NOVABASE_INSTANCE_SYNC_CONFIG` unset, run `novabase instance-sync
   fingerprint CONFIG --dir DATA_DIR` on both sides. Compare `algorithm` and
   `digest`; verify they match. Put that digest in both configs as
   `baselineDigest`. The command covers stored values in the selected scope and
   the actual bytes of selected local attachments, not SQLite page layout.
4. Set `NOVABASE_INSTANCE_SYNC_CONFIG` to the local config and start each
   instance over trusted direct HTTPS. Use NovaBase's normal managed TLS or
   `serve --https HOST:PORT --tls-cert-file CERT --tls-key-file KEY` for a
   trusted operator-managed certificate. The latter cannot run a plain HTTP
   listener. `peerOrigin` must be the peer's fixed `https://HOST:PORT`; HTTP
   forwarding headers do not count as TLS, and redirects are not followed.
   Protect these endpoints and credentials as server-to-server replication
   access. Only serve with the scope enabled for continuing writes; disabling
   the configuration is not a supported way to pause an enrolled pair.

Example shape, with both hosts and IDs for illustration only:

```json
{
  "node": "instance-main-node",
  "epoch": "instance-main-first-epoch",
  "slot": 0,
  "peer": "instance-other-node",
  "peerEpoch": "instance-other-first-epoch",
  "peerOrigin": "https://other.example.test:443",
  "collections": {"stable_collection_id": ["title", "body"]},
  "inboundTokenEnv": "NOVABASE_SYNC_MAIN_IN",
  "outboundTokenEnv": "NOVABASE_SYNC_OTHER_IN",
  "baselineDigest": "digest returned by the fingerprint command"
}
```

Disjoint field changes merge. When two peers disagree about the same field or
about deletion versus an edit, both causal versions are retained and a
provisional value may be displayed until review. Superusers can page through
`GET /api/novabase/instance-sync/v1/admin/conflicts/{collectionId}` and send
`POST .../conflicts/{collectionId}/{recordId}` with the returned `revision` and
`choices` mapping fields to replica slots. A stale revision is rejected.

## Limits and recovery

- Scope is explicit. Auth, schema, rules, system tables, relations, hidden or
  protected fields, auxiliary data and S3 storage are not synchronized. Collections using server-local auto-numbers cannot be enrolled. Match
  validation, required-field defaults and uniqueness policies on both peers;
  conflicts with local validation block the window rather than half-apply it.
- Local file fields support validated model writes, up to 8 MiB per file and
  10 MiB of attachments in a replication window. Direct changes to files or
  their references outside model writes are not supported. The separate
  SQLite archive keeps bytes needed by current values, pending edits and
  unresolved conflicts. Superseded files are pruned after the causal update
  commits, but tombstone history can grow. Watch storage growth.
- Bounded work prevents unending batches: a 10,000-change/16 MiB source
  backlog, 16 MiB payload or attachment window limit may require recovery.
  The backlog is staged every second once it reaches a quarter of that limit,
  including while the peer is unreachable, so it is reached only by writing past
  it faster than staging can run, such as one very large transaction. Staged
  windows wait on disk until the peer acknowledges them.
  A window is never silently truncated. Monitor stalled acknowledgments and
  available disk space. No automatic reseed runs on either peer.
- Preserve both original instances and their pending edits. Create an
  independent, checked copy with `novabase instance-sync recovery-snapshot
  NEW_PATH --dir DATA_DIR`. This creates a new `data.db` only and strips the
  pairing, without overwriting or restoring either live peer. It does not
  copy live attachment storage or auxiliary data. Reconcile remaining edits
  independently and restore files separately before verifying a common
  baseline with new epochs. In-place restore on an enrolled instance is
  blocked so old counters cannot replay under the same epoch.
