# Change data capture (Turbo Engine X100)

SQLite triggers record tracked inserts, changed fields on updates, and deletes
in the same transaction as the write. The same triggers run for API calls,
imports, direct SQL and ordinary mutations from another SQLite process. A
rolled-back write leaves no change.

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

## Before-images

Off by default. Turn them on to also keep what a write replaced:

```sh
NOVABASE_CDC='orders' NOVABASE_CDC_BEFORE=1 ./novabase serve
```

Each update then carries `before` with the old values of the changed columns,
and each delete carries the whole removed row (never password hashes or token
keys). Inserts have none. The choice is saved like the collection list, and
`NOVABASE_CDC_BEFORE=0` turns it off again. Old values already logged stay
until retention removes them.

```json
{"seq":2,"collection":"orders","op":"update","data":{"item":"paid"},"before":{"item":"invoice"}}
```

This makes the log hold more data: every update stores its old values and every
delete stores a full row. Leave it off unless a consumer needs them.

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

- No-op writes and updates limited to omitted credentials may leave no event.
- An implicit delete performed by SQLite's `REPLACE` conflict policy may not
  fire delete triggers if the writer disabled recursive triggers. Do not use
  `REPLACE` as a portable update or replication operation.
- Capture requires JSON-representable storage; raw SQLite BLOB values are not
  supported in tracked application columns.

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

Capture-off differences were within the variation of this short run; that is
not evidence of zero overhead. With capture on, median write rates were roughly
6-10% lower. Reproduce with `go run ./examples/local-testing/turbobench -bin ./novabase`
(add `-env 'NOVABASE_CDC=*'`).
