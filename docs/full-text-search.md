# Turbo Engine X100 full-text search

`GET /api/novabase/search/{collection}?q=quick+fox&limit=20` returns BM25-ranked records and short, HTML-escaped snippets. Only search-highlight `<mark>` tags are emitted as markup. Treat the snippet as escaped HTML or render it as plain text. The collection's List API rule applies to every returned record. Search is not available on views or system collections. Hidden fields, private auth email, and fields enrolled in field protection are not indexed.

- `mode=prefix` (default): all terms must match; the last term is a prefix. `quick fo` can match `quick fox`.
- `mode=exact`: each term must match a whole token, in any order.
- `mode=phrase`: the terms must be adjacent, in order, in one field.
- `field=title`: search only that searchable field. Without `field`, search across every eligible text, editor, email, and URL field. Queries are literal, limited to 32 terms and 2,048 UTF-8 bytes; they do not accept FTS operator syntax.

SQLite triggers update indexes inside the source write transaction, including normal SQL inserts, updates, and deletes. A rollback removes the index change too. An update that changes only unindexed fields skips index writes. A legacy index is rebuilt from the collection on first startup; take a database backup before upgrading and allow time for the backfill. After a search-field schema change, NovaBase rebuilds the affected index within the schema change. When field protection enrollment invalidates an index, the next search rebuilds the remaining searchable fields.

Restricted collections may return fewer than `limit` results: access rules are applied within a bounded pool of up to five times that limit. Scores are BM25 relevance, not probabilities. Direct SQLite writers must use an SQLite build with FTS5; do not manage the internal index tables or triggers directly.
