# Local file version history

Set `NOVABASE_FILE_VERSION_FIELD=documents.document` at server start to opt in
one non-system collection and one non-hidden, single-file field. The server
archives the previous bytes when an existing file is replaced or removed. It
stores metadata in SQLite and blobs under the data directory's `file_versions`
folder. This does not version remote object storage, multiple-file fields, or
files already overwritten before you turned it on.

- `GET /api/novabase/file-versions/{record}` lists older versions.
- `POST /api/novabase/file-versions/{record}/{version}/restore` makes selected
  bytes the current file and returns its new filename. The displaced current
  file becomes another version.

Both routes require authentication and the current record view rule. Restore
also requires the update rule and runs the record update form and hooks. There
are no historical public file URLs. Listing and restoring share the same
configured collection view and update budgets as ordinary record requests. Deleting the record deletes its history.

History keeps up to ten older files per record field, at most 20 MiB per file,
and 256 MiB total of referenced history. Replacing a file fails rather than
silently dropping history if it cannot archive the old file within those limits.
Older unreferenced files from interrupted writes are removed by cleanup. Keep
access to the data directory and backups private; changing or disabling the
configured field does not expose its stored blobs or automatically erase them.
