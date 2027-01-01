# Instance sync (Turbo Engine X100)

This opt-in feature syncs an agreed projection of ordinary base collections
between independently hosted NovaBase instances. Choose a direct pair (two
writers) or a hub (three to eight writers, including the hub). Every instance
can accept local writes while disconnected. Instances exchange authenticated,
acknowledged change windows on reconnect. This is not a whole-server backup
or a client-device sync API.

## Enroll a hub and spokes (three to eight writers)

The hub is slot `0`. Each other writer has one fixed slot and talks only to
that hub. Each node keeps writing locally if disconnected. The hub merges
changes and sends them to every spoke. For example, two school offices can
record registrations while the hub is offline. On reconnect, an edit to a
student's name from one office and to their address from the other both land.
If the offices change the same address differently, both values are retained
for review. Offline writes are not a distributed lock or global uniqueness
check. Use a single authoritative writer for operations that require one.

Follow the matching baseline and HTTPS steps below for **every** instance.
Replace the pair-specific settings (`peer`, `peerEpoch`, `peerOrigin`, and the
root-level token env names) with these fields:

```json
{
  "node": "instance-school-north",
  "epoch": "instance-north-epoch1",
  "slot": 1,
  "members": [
    {"node": "instance-school-hub0", "epoch": "instance-hub-epoch001"},
    {"node": "instance-school-north", "epoch": "instance-north-epoch1"},
    {"node": "instance-school-south", "epoch": "instance-south-epoch1"}
  ],
  "links": {
    "0": {"origin": "https://hub.example.test:443", "inboundTokenEnv": "NB_NORTH_IN", "outboundTokenEnv": "NB_HUB_FROM_NORTH"}
  },
  "collections": {"stable_collection_id": ["title", "body"]},
  "baselineDigest": "digest returned by the fingerprint command"
}
```

This is the north spoke's config. The south spoke has a link to `0` and the
hub has links to `1` and `2`. The hub's north link uses `NB_HUB_FROM_NORTH`
for inbound and `NB_NORTH_IN` for outbound; the other link needs its own two
credentials. Use the same ordered `members` and same verified scope and
baseline everywhere. Do not change an enrolled node's slot, epoch, or group.

A disconnected spoke does not hold up delivery to other spokes. The hub
stores each outgoing window once and keeps it until every spoke acknowledges
it. Watch disk space and stalled deliveries; a spoke that stays offline can
retain windows indefinitely. If the hub is down, local writes still work, but
spokes cannot exchange them until it returns. There is no automatic failover
or membership change. Existing pairs keep using their existing configuration.
To turn a pair into a hub group, reconcile pending edits first and enroll new
copies with fresh epochs from a verified common baseline; do not edit a live
pair manifest in place.

## Enroll a pair (two writers)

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

Disjoint field changes merge in either topology. Concurrent assignments to
the same field are retained for review. The lowest active slot supplies the
provisional field value; a concurrent delete hides the row until resolved. Superusers can page through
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
  available disk space. No automatic reseed runs on any peer.
- Preserve every original instance and its pending edits. Create an
  independent, checked copy with `novabase instance-sync recovery-snapshot
  NEW_PATH --dir DATA_DIR`. This creates a new `data.db` only and strips the
  pairing, without overwriting or restoring any live peer. It does not
  copy live attachment storage or auxiliary data. Reconcile remaining edits
  independently and restore files separately before verifying a common
  baseline with new epochs. In-place restore on an enrolled instance is
  blocked so old counters cannot replay under the same epoch.
