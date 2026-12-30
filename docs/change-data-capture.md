# Change data capture (Turbo Engine X100)

SQLite triggers record every insert, update and delete of a tracked collection
in the same transaction as the write. Record API calls, hooks, batch requests,
imports, raw SQL and other processes writing to `data.db` are all captured. A
rolled back write leaves no change.

## Turn it on

```sh
NOVABASE_CDC='*' ./novabase serve              # every application collection
NOVABASE_CDC='orders,users' ./novabase serve   # only these
NOVABASE_CDC=off ./novabase serve              # remove capture
```

The choice is saved in the database. A later start or CLI command without the
variable keeps capturing. A listed collection that does not exist yet (for
example one created by a pending migration) is matched by name once created.
System collections and `_` collections are never tracked.

## Read the feed

Superuser only:

```
GET /api/novabase/changes?after=0&limit=100&collection=orders&wait=25&until=
```

```json
{"items":[{"seq":1,"collection":"orders","collectionId":"pbc_1","recordId":"k2...","op":"insert",
  "data":{"id":"k2...","item":"invoice"},"at":1798666000000,"schema":"9f0c..."}],
 "cursor":1,"head":1}
```

- `seq` follows commit order and is never reused. Pass `cursor` back as `after`.
- `data` holds stored column values: all for an insert, only changed columns
  for an update, none for a delete. Password hashes and token keys are never
  served. Protected (encrypted) fields appear as ciphertext.
- `wait` (0-30 seconds) long-polls. Writes made through the app wake it at
  once, writes from other processes within a second.
- A page can split a transaction. To apply only whole transactions, keep the
  first response's `head`, page with `until={head}`, then apply everything
  together.
- `schema` changes when the table's columns change.
- `410` means the cursor is older than the retained log: take a new snapshot.

Changes are kept 7 days (`NOVABASE_CDC_RETENTION_DAYS`, 1-365), and longer
while a registered in-process consumer has not read them.

## Limits

- File bytes are not in the feed, only file names.
- Creating or dropping a collection is not a row change and is not listed.
- To drop or rename a tracked column, use the collection editor or API. A raw
  `ALTER TABLE ... DROP COLUMN` fails while the trigger refers to the column.
- The log contains record values, including values of since-deleted records
  until retention removes them. Protect backups as you protect the data.
  Enabling field protection removes that field's earlier values from the log.

## Measured cost

2 CPU Linux x86-64 sandbox, load generator on the same machine, three
alternating rounds of 4 seconds, zero request errors. Median requests per second:

| scenario | v0.1.10 | capture off | capture on |
| --- | --- | --- | --- |
| create, 1 client | 632 | 621 | 577 |
| create, 20 clients | 916 | 920 | 844 |
| create, 100 clients | 910 | 923 | 852 |
| update, 20 clients | 839 | 824 | 751 |
| reads while 20 clients write | 2903 | 2912 | 3011 |
| writes while 20 clients read | 103 | 107 | 97 |

With capture off, results match v0.1.10. With it on, writes are roughly 6-10%
slower. Reproduce with `go run ./examples/local-testing/turbobench -bin ./novabase`
(add `-env 'NOVABASE_CDC=*'`).
