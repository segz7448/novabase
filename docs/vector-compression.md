# Turbo Engine X100 vector compression

Per collection vector field, set `encoding` on its `_nb_vector_fields` record. The default stays `float32` for existing and new configurations. Choose another encoding only after checking recall on queries representative of the app.

| Encoding | Vector bytes per dimension | Use when |
|---|---:|---|
| `float32` | 4 | You want an exact binary scan and no candidate-selection loss. |
| `int8` | 1 | You want a smaller index and a close approximation. Start here. |
| `int4` | 0.5 | You need a smaller index and have checked your recall. |
| `binary` | 0.125 | Space matters most and you can tolerate missed candidates or make exact queries when needed. |

Lengths round up to full bytes. The 4×, 8× and 32× ratios refer to vector payloads at dimensions divisible by eight, not the SQLite file. IDs, per-vector metadata, page overhead and the original JSON all still take space. Switching encoding rebuilds the secondary index transactionally from its source field and may hold the write lock while it backfills. If a change fails, the prior config and index stay in place. SQLite can reuse pages freed by a rebuild; the database file does not necessarily shrink right away.

Existing `POST /api/novabase/vector/{collection}/search` requests continue to work. With a compact index, NovaBase scans the compressed bytes and reranks a limited shortlist using the original vectors. Returned cosine/dot/L2 scores have full float32 input precision, but an approximate search can miss candidates that would rank higher in the full set. The response includes `encoding` and `approximate`. Set `"exact": true` to scan the original vectors without changing the compact index when candidate recall must be exact; this parses JSON and can be slower. Collection List API rules still apply, and restricted searches filter within a bounded pool. Hybrid search uses the field's configured index; independent vector buckets are unchanged.

## Verification

Run `go test ./plugins/vector -run '^TestCompactRecall$' -v` for a deterministic clustered fixture, or supply `NVEC_FIXTURE=/path/to/fixture.json` with `{"vectors":[[...]],"queries":[[...]]}` to compare a representative corpus. The test compares recall@10 against exact float32 cosine, dot and L2 and checks that returned scores match. A recall result from one dataset is not a promise about another.

`go test ./plugins/vector -run '^$' -bench '^Benchmark(Exact|Compact)Vector$' -benchtime=400ms -count=3` compares the search kernels (including reranking) over 8,000 384-dimensional indexed vectors. It reports stored vector payload and the index table plus key-index pages, excluding source data. It does not measure network overhead or performance under concurrent load. Vector indexes follow normal record model saves and deletes; direct edits to the original vector by raw SQL are not automatically reindexed. To reconcile such edits, resave the vector field configuration to rebuild.
