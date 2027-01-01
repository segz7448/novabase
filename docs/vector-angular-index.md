# Optional angular vector index

Set `index` to `angular12` on an existing `_nb_vector_fields` record to enable
candidate indexing for cosine vectors from 32 to 8192 dimensions. Leave it
empty to keep the existing scan. This can be used with float32 or the existing
compact encodings. Changing the index rebuilds the stored vector data in one
transaction; allow time and working disk space for the rebuild. Disable
angular indexing before renaming or deleting the source collection, or
changing its vector field. Rules and other fields can change as usual. Do not
configure a protected field as a vector source.

The index stores a small label per vector. Search uses nearby angular cells to
pick candidates, then scores them with the normal cosine distance and existing
reranking. That avoids scanning unrelated cells on many datasets, but it can
miss a result that exact search would return. If a query finds too few
candidates in the selected cells, NovaBase falls back to an exact scan of the
source vectors. A committed edit also leaves a durable note until indexing
catches up. Queries use the source while anything is pending, and a restart
replays the pending entries.
Cluster shape and query mix affect both speed and recall. No external search
service or machine learning job is needed.

- Vector query: `POST /api/novabase/vector/{collection}/search`. `index` and
  `approximate` describe the configured search path. Set `exact: true` to
  bypass both angular candidate selection and compact approximation.
- Hybrid query: `POST /api/novabase/hybrid/{collection}`. Its `vector` metadata
  names the index and encoding, and whether the vector leg may be approximate.
  Set `exactVector: true` to leave BM25 and rank fusion unchanged while running
  the vector leg exactly. List rules still apply to every result.

Compare exact and indexed searches on your own representative load. The repo
fixture measures recall@10 against exact cosine scores and compares local
query time on 8,000 vectors of 384 dimensions:

```sh
go test ./plugins/vector -run TestAngularRecallAndExactScores -bench BenchmarkAngularQuery -v
```

The default index, existing vector buckets, dot product and L2 are unchanged.
