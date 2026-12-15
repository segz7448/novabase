# Record history and draft/publish

Two editorial tools in one plugin:

- **History**: opted-in collections snapshot every create, update and delete. Any version can be restored, including a deleted record under its original id. The last 50 snapshots per record are kept.
- **Drafts**: edits live in a separate drafts store, invisible to the live API, until published. Publishing runs the payload through the normal validation and hooks.

Both are superuser-only (editorial tools, like Payload CMS or Strapi workflows).

Open **Studio > Build > History**.

## History API

- `PUT /api/novabase/revisions/rules` with `{"collection":"pages"}` starts tracking a collection; `DELETE` with the same body stops (snapshots stay). `GET /rules` lists tracked collections.
- `GET /api/novabase/revisions/history/{collection}/{record}?limit=20` lists snapshots, newest first: `version`, `op` (create/update/delete), the full record `data`, and `createdMs`.
- `POST /api/novabase/revisions/restore/{collection}/{record}/{version}` writes the snapshot back: an update when the record exists, a create with the original id when it was deleted. The restore itself is snapshotted.

## Drafts API

- `PUT /api/novabase/revisions/drafts/{collection}/new` with `{"record":"<id or empty>","data":{...}}` saves a draft. Empty `record` means the draft creates a new record on publish; with `record`, the target must exist. The response `id` addresses the draft; `PUT` again with that id to update it.
- `GET /api/novabase/revisions/drafts/{collection}` lists drafts.
- `POST /api/novabase/revisions/drafts/{collection}/{id}/publish` writes the draft into the live collection through normal validation (a missing required field fails cleanly) and consumes the draft.
- `DELETE /api/novabase/revisions/drafts/{collection}/{id}` discards a draft.

Draft data is a JSON object keyed by field name; file fields cannot be drafted.
