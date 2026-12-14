# Point-in-time recovery

Enable the embedded SQLite archive with `NOVABASE_PITR_DIR` set to an absolute,
private local directory outside the live data directory. Use a different archive
for each instance; do not point multiple processes at the same live SQLite file
or archive. The parent directory must exist, owned and controlled by the server
operator. The archive directory itself must not be a symlink and must not be
readable or writable by other accounts. Unix permissions are required; Windows
is not enabled. On Linux, for example:

```sh
mkdir -m 700 "$HOME/novabase-recovery"
NOVABASE_PITR_DIR="$HOME/novabase-recovery" ./novabase serve
```

The same NovaBase process uses Litestream's local file backend to capture
committed WAL changes. No separate worker, network storage or paid service is
required. When enabled, Litestream owns checkpointing instead of the normal
Turbo WAL loop. The archive is asynchronous: changes may be grouped under the
same checkpoint. It records archive times, not the exact commit time of every
API request. On startup, shutdown, or after unavailable storage, there can be
unarchived writes; don't substitute this archive for verified backups. Local
recordings on the same disk cannot survive loss of that disk. A separate local
disk can be used without an external service.

**Studio → Backups → Point-in-time recovery** shows archive health, date range,
and checks the contiguous archive plan for a timestamp with its actual
checkpoint. If the plan is stale or outside the archived range, wait for the
sync to catch up or choose an earlier point. Restore writes a verified private
copy to a *new* file, without taking down the app or changing live SQLite:

```sh
NOVABASE_PITR_DIR="$HOME/novabase-recovery" ./novabase pitr restore \
  "$HOME/recovered.sqlite" --at '2026-12-14T21:00:00Z'
```

Choose the time from your own archive, not the example. The command will not
write inside the live data or archive directory and cannot replace an existing
file. The copy contains raw primary SQLite data (including auth records), so
only authorized operators should read or copy it. This does not rewind
`auxiliary.db`, file or S3 bytes, hooks, or any outside side effect. There is
no Studio command to replace the running database from this archive. To perform
an existing full ZIP restore instead, stop the server and restart without the
PITR setting. Then configure a new archive location for the restored instance;
do not append a rewritten database to its old archive.

The archive targets a rolling seven-day history with full bases created up to
about every six hours when changes are being captured. Pruning preserves an
older recovery base when required, so the exact range can vary. A 4 GiB alert
is a warning, not a hard quota; use adequate disk space and watch archive health.

Archive engine: [Litestream v0.5.20](https://github.com/benbjohnson/litestream/tree/v0.5.20),
[Apache License 2.0](../third_party/licenses/litestream-Apache-2.0.txt).
