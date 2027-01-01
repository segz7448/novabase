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
retain windows indefinitely. In this fixed-hub mode, if the hub is down, local
writes still work, but spokes cannot exchange them until it returns. For a hub
that moves by itself, use [automatic hub failover](#automatic-hub-failover).
Only the failover mode can change
membership while running. Existing pairs keep using their
existing configuration.
To turn a pair into a hub group, reconcile pending edits first and enroll new
copies with fresh epochs from a verified common baseline; do not edit a live
pair manifest in place.

## Automatic hub failover

Add `"failover": true` to every instance's config. Slots `0`, `1` and `2` are
voters. They elect one of themselves as the hub, and if it stops, the other two
elect a replacement. A change is acknowledged to its writer only after two
voters have stored it, so a hub failure does not lose acknowledged changes.

- **Links.** Each voter needs a link to every other instance. Slots `3` to `7`
  link only to the three voters. Every direction has its own credential.
- **Two of three voters must be up** to exchange changes. With one voter left,
  every instance keeps accepting local writes and delivers them when a second
  voter returns.
- **Enrollment.** Turn this on only for new copies from a verified common
  baseline with fresh epochs. Do not add `failover` to an enrolled group.
- **Members.** Slots `3` to `7` can be added and removed while the group runs,
  as described below.
- **Which three.** The voters are always the first three slots. Put them on
  separate machines that can reach each other. Each voter must be able to reach
  the others over HTTPS. A lost voter can be rebuilt in the same slot; moving
  the role to another slot is not supported.
- **Storage.** Voters keep election state and the shared feed in
  `instance_raft.db` in the data directory. Do not delete, copy or restore it
  separately. A node refuses to start with a file left from another pairing.
- **Disk use.** Voters discard a change once every instance, including all
  non-voters, has saved it. One instance that stays offline makes the voters
  keep every later change. There is no automatic limit or eviction, so watch
  disk space.
- **Status.** Superusers can read `GET
  /api/novabase/instance-sync/v1/admin/election`: the observed hub slot, this
  instance's applied position and, on voters, the feed head, what has been
  discarded and the position each slot has confirmed.
  In Studio, open **Operate > Replication health** for the queued write
  windows, local positions and each slot's lag. The page loads on open and
  when you select **Refresh positions**; it does not ping replicas. A writer
  only shows its own state. On a voter, `/api/novabase/instance-sync/v1/admin/health`
  reports that voter's latest known positions. A stalled slot can hold back
  cleanup even when the other slots are caught up.
- **Timing.** Election normally takes a few seconds and writers retry within
  about three seconds. This has been tested on one machine, not across regions.
- **Distance.** Far-apart voters were simulated on one machine by delaying every
  link 150 ms each way. The hub stayed put under steady writes, a replacement
  was agreed within a few seconds and the backlog cleared within seconds of the
  last write. Each confirmed change needs round trips to the hub and to a second
  voter, so distant writers lag more. Real wide-area links, packet loss and
  longer delays have not been tested.

### Add or remove a member

Give each voter a link for the free slot before adding it (the same `links`
entry as any other writer, with new credentials). Adding a link takes a
restart, so restart voters one at a time; the other two keep the hub running.

1. Ask the election status which slot is the hub, and send it (superuser)
   `POST /api/novabase/instance-sync/v1/admin/members` with
   `{"slot": 4, "node": "instance-school-east", "epoch": "instance-east-epoch01"}`.
2. On a running, fully synced member, run `novabase instance-sync join-copy
   instance-school-east NEW_DIR --dir DATA_DIR`. It refuses while that member
   has undelivered edits or has not yet seen the addition.
3. Move `NEW_DIR` to the new machine as its data directory. It is a copy of
   the whole database, including superuser accounts, settings and any queued
   jobs, plus local files. Protect it like a backup, and review anything that
   would run twice, such as pending webhooks, before starting it.
4. Give the new member the same config as the others with its own `node`,
   `epoch`, `slot` and links to the three voters. Keep `members` as the group
   started; do not add itself to that list. Start it.

To remove a member, send the hub `{"slot": 4, "remove": true}`. Its later
changes are refused, it can no longer read the feed, and voters stop keeping
changes for it. Edits it had not delivered stay only on that machine. To bring
it back, add it again with a new epoch and a new join copy. The three voters
cannot be removed or replaced.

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

### Bring up a member from a snapshot

Use this for a later member that starts from the group's original baseline
copy instead of a full copy of a running instance, including one whose disk was
lost or one in a distant region. Voters do not keep old history, so it takes a
snapshot of the synced rows and then follows the feed.

1. Restore an untouched copy of the baseline the group started from, with the
   same collections. Do not serve it or edit it.
2. Add the member as above. To rebuild a slot that still has a member, remove
   it first, and always use a new `epoch`. The same `node` name is fine.
3. Write its config, set the link credentials in the environment, and run
   `novabase instance-sync catch-up CONFIG --dir DATA_DIR`. It asks a voter for
   the snapshot over the member's link and merges it. Retry if the voter has
   not seen the addition yet.
4. Start it. A new member refuses to serve until `catch-up` has succeeded.

The snapshot carries only synced fields, their files and replication cursors.
Accounts, settings and other collections stay as your baseline copy has them.
It is imported in one transaction, so a large group needs time and disk space
on both sides; large snapshots and real cross-region links have not been
tested. Anything the lost machine had not delivered is gone. Use the voter
procedure below for slots 0 through 2.

### Replace a voter after permanent disk or region loss

The two surviving voters must still be healthy. This changes the lost voter's
Raft ID in the same slot, without a cluster-wide restart. Upgrade all voters to
this version before doing this. Do not run this for a temporary outage or use
an old backup of `instance_raft.db` to recover a voter.

1. Fence the lost instance: stop its service or block its network so it cannot
   reach the voters or receive application writes, even if its region returns.
   Keep any old disk for manual reconciliation, never to restart that ID.
2. On the current elected hub, run `novabase instance-sync voter-copy
   DONOR_CONFIG LOST_SLOT NEW_DIR --dir DONOR_DATA_DIR`. It prepares a private
   data directory, including the donor's app data and files and the applied
   consensus history, but excludes the donor's vote and any unapplied log
   suffix. It refuses a donor with pending edits or that has not applied the
   lost writer's prefix. Let the donor catch up and retry with a new directory
   if it refuses. Treat this entire copy like a database backup. It includes
   the donor's accounts and settings, not the lost host's unsynced data.
3. Bring the directory to the new host. Use the lost slot's config and link
   setup, arranging for the other instances' HTTPS links for that slot to
   reach the new host. Keep client traffic off it while joining. Start the
   replacement only once, from that directory. It will not vote or submit
   writes until it is admitted. Never start a second copy of that directory.
4. On the elected hub, POST `oldID`, `newID` and `restoredWriterHead` from the
   copy command to `/api/novabase/instance-sync/v1/admin/voters/replace` with
   superuser authorization. The two surviving voters commit the change
   together. If it times out, inspect `/admin/election` before retrying, and
   do not use two different prepared copies. If the hub reports a stale writer
   head, keep the lost host fenced and prepare a fresh copy from the hub.
5. Wait for `/admin/election` on the replacement to show its new `voterID`,
   `voting: true`, and an applied position caught up to the hub. Then route
   client traffic to it and verify it is taking and replicating writes.

A replacement cannot recover edits that existed only on the lost disk. Losing
both surviving quorum copies is not covered by this procedure. Restore the
unsynced scope separately from private backups as needed.

## Conflict-free fields

By default, two different values written to one field are both kept for review.
For two kinds of field you can choose to combine them instead. Add `crdt` to
every instance's config, naming fields that are already in `collections`:

```json
"crdt": {"stable_collection_id": {"views": "counter", "labels": "set"}}
```

- `counter`: a number field set to whole numbers only. Each instance's increases
  and decreases are added together. Writing a plain value counts as the change
  from what that instance showed, so two copies that both "reset to 0" from 10
  each subtract 10 and the result is -10. Use a normal field where the last
  reviewed value matters more than the sum. Stock levels that must not go
  below zero are not safe as offline counters.
- `set`: a multiple select that allows all of its choices at once. Adds and
  removes combine. If one copy adds a choice while another removes it, it stays.
  The order of choices is not preserved.

A counter holds up to about 560 trillion in either direction; replication stops
on a larger value. Neither may be required, and a counter may not have a minimum or maximum,
because a correct merge could then fail validation and stop replication.
Text, dates, relations and other fields keep the review behaviour. The choice
is part of the group's identity: set it before enrollment, from a common
baseline, and do not change it on a running group.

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
