# Writable database branches

Create a private, writable SQLite branch of a NovaBase primary database:

```sh
novabase branch create ./preview --dir ./pb_data
```

The command prints the database path and the method. On Linux, a filesystem
that supports shared-block cloning can fork a WAL-mode database without
copying every database page. Use `--require-reflink` if a full copy is not
acceptable. The fast path briefly holds SQLite's writer lock to capture a
consistent database and WAL; it does not stop the parent server. Its speed
still depends on the filesystem and the amount of retained WAL. On other
filesystems the default is a verified online SQLite copy, which takes time
and disk space proportional to the database size.

Open the branch as `preview/branch.db` with SQLite. If a `branch.db-wal` file
exists, keep it alongside the database. Do not use the destination until
creation succeeds. The branch starts with the parent's committed database
state and then diverges. Its changes do not flow back to the parent.

This branches the primary database only. It does not start a NovaBase server,
copy the auxiliary database, files, replica consensus state or environment,
or enable syncing, deployment, or merge. The primary database may contain
private records, accounts and settings. Store and share the branch as you
would the source database, not as a public preview build. To try again, pick
an unused directory; this command never replaces a branch.
