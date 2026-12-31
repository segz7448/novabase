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
entries, and checks both SQLite databases. It rejects unsafe paths, duplicate
entries, links and oversized archives. The verification limit is 2 GiB of
extracted files. For a backup stored remotely, provide a local copy of the ZIP.

It starts NovaBase core and its HTTP routes on the copy, checks health and
collections, checks that an existing superuser is ready for password sign-in,
and exercises sign-in with a temporary synthetic account. When MFA is required,
it verifies that sign-in reaches a valid challenge without sending a code. It
does not start operator hooks, open a network listener, or replace live data.

Supply the same NovaBase key configuration as the backup; for locally managed
recovery keys use `--dir` to point to a deployment with the matching keys. The
check does not authenticate the archive's origin, log in as a real administrator,
or verify local or remote blob integrity. See [owner recovery](owner-recovery.md)
for rescue snapshots and restoration.
