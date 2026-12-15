# CSV/JSON import

Import a spreadsheet or JSON array into any base collection from Studio, with column mapping, a dry-run mode, per-row error reporting, and all-or-nothing aborts. This fills one of the most-requested gaps in the PocketBase ecosystem (Supabase's table editor has CSV import; PocketBase does not).

Open **Studio > Build > Import**: pick a collection, choose a `.csv` or `.json` file, review the column mapping (columns matching field names map automatically; remap or skip any column), then **Dry run** to validate every row without writing, and **Import** to commit.

## API

`POST /api/novabase/import/{collection}` (superuser-only). JSON body:

```json
{
  "format": "csv",
  "data": "title,price,active\nChair,49.5,true\n",
  "dryRun": true,
  "onError": "abort",
  "mapping": {"Product Name": "title", "ignored column": ""}
}
```

- `format`: `csv` or `json`; when omitted, data starting with `[` is treated as JSON, otherwise CSV. CSV needs a header row; JSON needs a top-level array of objects (scalars are stringified, nested values become JSON text).
- `mapping`: source column to field name; `""` skips the column. Columns not listed auto-map to the field with the same name when one exists.
- `dryRun`: validate all rows inside a transaction that never commits; the response reports what would import.
- `onError`: `abort` (default) rolls the whole import back on the first bad row, so a failed import leaves no partial data; `skip` imports valid rows and reports the rest.

Values are typed by the collection schema: numbers, booleans and dates validate and store as their real types, bad emails and missing required fields fail per row. Multipart upload is also accepted: send the file as `file` and the same options as a JSON `options` form field. Limits: 64 MB, 50,000 rows, 100 reported errors.

The response:

```json
{"dryRun": false, "total": 2000, "imported": 1997, "failed": 3,
 "errors": [{"row": 12, "message": "contact: must be a valid email"}]}
}
```

`row` is 1-based over data rows (the header is not counted).
