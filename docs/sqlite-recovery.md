# SQLite recovery checks

Use the CLI from the same NOVABASE build you plan to run. Both commands work
locally without starting a web server. They do not perform a production restore
or apply a migration to your primary database.

## Rehearse pending migrations

```sh
novabase rehearse-migrations --dir ./pb_data --migration-source ./pb_migrations
```

The command copies `data.db` and `auxiliary.db` into a private temporary directory
using SQLite snapshots. It uses the migration history in the copy and runs the
normal `migrate up` there. Review any changed or removed schema objects before
running the real migration. A rehearsal failure is a nonzero exit. A passing
rehearsal does not guarantee that a data-only rewrite preserved your application's
invariants. Have a verified backup and test app-specific assumptions as well.

Use only trusted, self-contained migration scripts with no external side effects.
Data directories are isolated, but this is **not** a security sandbox for the
migration code: scripts can have filesystem or network access. Hooks, functions,
provider environment variables, external assets and encrypted-settings keys are
not copied into the rehearsal environment. Keep the migration sources unchanged
while copying them. The two SQLite snapshots are taken separately.

The default script directory is `pb_migrations` next to the data directory; pass
`--migration-source` for any other location. Rehearsal copies direct, regular
`.js` or `.ts` files, subject to size and count limits. It removes its temporary
files on exit.

## Verify a backup with an isolated restore

```sh
novabase verify-backup ./pb_data/backups/nb_backup_example.zip
```

The command extracts the archive to a private temporary copy, validates archive
entries as they are read, and opens both SQLite databases read-only. It checks
SQLite integrity and looks for the core collection and log tables. It rejects
unsafe paths, duplicate entries, links and oversized archives. The verification
limit is 2 GiB of extracted files. For a backup stored remotely, provide a local
copy of the ZIP.

This checks the local archive. It does not authenticate its origin, simulate app
startup, verify a complete inventory of blobs, or check objects in external
storage. It never replaces your live data and is not a failover process.
