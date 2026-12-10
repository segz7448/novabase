# Embedded SQLite extension functions

The built-in Go driver exposes `nb_sha256(text_or_blob)` and `nb_lower(text)` in SQLite queries. These functions are deterministic and accept NULL. `nb_lower` performs Unicode lowercase conversion, not locale-specific case folding. Full-text search remains available through the bundled FTS5 engine.

Go applications embedding NOVABASE can register additional trusted Go scalar functions with `core.RegisterSQLiteScalarFunction` during program startup before opening any database. This is a compile-time extension point. There is no `load_extension` switch, arbitrary `.so` or `.dll` loading, or API for registering server-side code. The embedding application must ensure its callbacks are bounded and safe to run from SQL.
