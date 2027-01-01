# PostgreSQL clients

Tools that speak the PostgreSQL wire protocol, such as `psql`, can read a
NovaBase database. It is off unless you set an address:

```sh
NOVABASE_PGWIRE=127.0.0.1:5432 novabase serve
psql "host=127.0.0.1 user=you@example.com dbname=novabase"
```

Log in with a superuser email and password. To listen beyond the machine itself,
TLS is required: set `NOVABASE_PGWIRE_CERT` and `NOVABASE_PGWIRE_KEY`. With a
certificate configured, unencrypted connections are refused. Clients using
`sslmode=require` encrypt but do not check who they reached; use
`sslmode=verify-full` across networks.

## What works

- `SELECT`, `WITH`, `VALUES` and `EXPLAIN`, with `$1` style parameters, through
  the simple and extended query protocols.
- `BEGIN`, `COMMIT` and `ROLLBACK` for a stable read snapshot. An idle
  transaction is closed after one minute.
- Query cancel, a 30 second statement limit, and at most 16 connections.

## Limits

- **Read-only.** The database file is opened read-only, so nothing here can
  change data. Write through the API, which runs rules and hooks.
- **The SQL is SQLite's**, not PostgreSQL's. PostgreSQL functions, `::` casts,
  `pg_catalog` and psql commands such as `\dt` do not work. List tables with
  `SELECT name FROM sqlite_schema WHERE type = 'table'`.
- **Every column is sent as text.** Drivers return strings unless you convert
  them, and some strict drivers refuse to send numbers for untyped parameters.
- Results over 10,000 rows or 16 MB are refused, never truncated. Add a `LIMIT`.
- `SET` is accepted and ignored. Savepoints and `COPY` are not supported.
- Tested with `psql` and `psycopg2`. Other drivers, ORMs and BI tools that read
  PostgreSQL catalogs at startup are likely not to work.

## Access

This is full superuser read access, the same as the SQL console. Access rules do
not apply, and it can read account records. Protected fields stay encrypted.
`SuperuserIPs` is enforced against the connecting address; behind a local proxy
or tunnel that address is the proxy's. Sign in is refused when superusers require
a second factor, and after five failures from one address in a minute. Changing
a superuser's password ends their open connections at the next query.
