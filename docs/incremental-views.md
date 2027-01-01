# Incremental materialized counts

Opt a collection into grouped counts on one visible text field. Existing
records are counted once at installation, and later inserts, updates and
removals maintain the count in the same SQLite transaction as the write.

```sh
novabase materialized create orders_by_status orders status --dir ./pb_data
novabase materialized read orders_by_status --dir ./pb_data
novabase materialized drop orders_by_status --dir ./pb_data
```

The read command returns an array of group keys and counts. Choose a field
with a manageable number of groups; the command refuses to print more than
1,000 groups. Large initial backfills hold SQLite's write lock while the view
is installed. Other collections pay no per-write overhead for this feature.

This first view type supports one text key and `COUNT(*)`, not arbitrary SQL
or joins. Protected fields cannot be used. Drop dependent views before
renaming a source collection, changing its group field, deleting it, or enabling
protection on the group field. It runs locally, with no polling or public API. The backing tables
contain data derived from the collection and should be kept as private as
that collection. Treat those tables and their triggers as managed state, not
as editable application tables.

Normal NovaBase record writes and ordinary SQLite `INSERT`, `UPDATE` and
`DELETE` maintain the views. Do not use external `INSERT OR REPLACE` or
`UPDATE OR REPLACE` on a source table: SQLite can omit the replacement's delete
triggers. Drop and recreate the view around raw imports or schema changes.
The read command refuses to report counts if a required trigger is missing.
