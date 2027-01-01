# SQLite performance advisor

Set `NOVABASE_SQLITE_ADVISOR=1` before starting NovaBase. Open **Studio > Operate > SQLite advisor**, or call `GET /api/novabase/sqlite-advisor` with a superuser token. It is off by default. It uses the existing primary SQLite database and requires no accounts or services.

The advisor measures completed database reads (including row materialization, excluding response serialization and HTTP cache hits). It groups simple, parameterized, single-field equality filters by collection and field. It also recognizes a single sort on a different field of the same collection. It does not store SQL text, bound values, usernames, or raw SQLite plan text. It does not make suggestions about views, hidden/system fields, joins, permission predicates, multiple sort fields, sort expressions, complex filters, or unrecognized query shapes. The report shows up to 20 recognized patterns, once each has at least five observed reads. Groups are bounded to 256 per process; p95 uses each group's most recent 128 timings. A restart clears the samples. The report counts recognized reads it had to skip after reaching the group limit.

Plans are recalculated on refresh with SQLite's read-only `EXPLAIN QUERY PLAN`, using a representative filter and sort probe. This is not a replay of the original query or parameter. A full scan or a separate sort on the probe produces a candidate `CREATE INDEX` statement. For a filter plus sort, the candidate puts the filter column first and the sort column second, so the same index can serve both directions. A probe that already uses an index for the filter and needs no separate sort produces no candidate. Review the write and storage tradeoff, benchmark with representative data, and apply any chosen change as a reviewed migration so your schema history stays accurate. The advisor never applies a change unless you turn on automatic indexing.

## Query profile

Set `NOVABASE_QUERY_PROFILE=1` to time every successful read on the primary
database, not only the simple filters above. Reads are grouped by their SQL with
string, number and blob literals, double quoted text and comments removed.
Backtick and bracket names are kept. The report shows the 20 groups that took
the most total time, with count, p50 and p95. It is held in memory, bounded to
256 groups, cleared by a restart and visible to superusers only. Writes are not
timed.

## Automatic indexing

Set `NOVABASE_AUTO_INDEX=1` (this also turns the advisor on) to let the server
create the suggested index itself. Once a minute it takes at most one pattern
with at least 50 reads, a p95 of 2 ms or more, and a table of 1,000 to 1,000,000
rows. It adds the index to the collection's definition, checks that SQLite's
planner uses it and undoes it if not. At most three per collection.

An index speeds up reads and costs disk space and time on every later write.
Building it blocks writes for as long as the build takes. Delete one from the
collection's index list and it is not created again. Turning the setting off
keeps the indexes already made. It handles only the single-filter patterns the
advisor recognizes, which usually means superuser or open-rule list requests.
It does not rewrite queries. Automatic changes are not written to your
migration files.
