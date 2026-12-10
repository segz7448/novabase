# Vector buckets

An authenticated record can create an independent SQLite vector bucket without creating a collection or embedding each vector in an application record. Each bucket belongs to the authenticated account, keyed by auth collection and user ID. Other accounts cannot access its vectors even if they create a bucket with the same name.

All routes are under `/api/novabase/vector-buckets`. `GET /` lists your buckets. `POST /BUCKET` takes `dimensions` (1 to 2048) and `metric` (`cosine`, `dot`, `l2`). `PUT /BUCKET/items/KEY` sets a JSON `vector`. `GET` on that item returns its key and vector, while `DELETE` removes the item. `POST /BUCKET/search` takes a query `vector` and optional `limit` (up to 100), and returns ranked keys and scores. Cosine and dot use similarity scores; `l2` returns negative Euclidean distance. `DELETE /BUCKET` removes all of its vectors.

Limits: 16 buckets per account, 10,000 vectors or 32 MiB of vector bytes per bucket, and a bounded search rate. Cosine rejects zero vectors. Vectors store as compact float32 blobs with an exact scan, not ANN, S3, or an external vector service. This first version does not implement shared bucket ACLs, metadata filters, or automated embedding.
