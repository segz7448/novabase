# Plan schema changes

Use **Studio → Schema change plan** or compare two full app collection schema
exports (one from the live target, one from Git):

```sh
./novabase schema-plan --current live.json --desired desired.json --renames renames.json > plan.json
```

The planner compares stable collection and field IDs. A different name with a
matching ID is a rename candidate, not a deletion followed by an addition. A
rename without a matching explicit confirmation is blocked. Confirm it with
an array like the following, using the actual IDs in the export:

```json
[{"collectionId":"COLLECTION_ID","fieldId":"FIELD_ID","from":"email","to":"contact_email"}]
```

Studio accepts `{ "desired": [...], "renames": [...] }` or an export array.
Use a full export; an omitted app collection is listed as a removal. System
collections and provider/token configuration are out of scope and are not
copied to the generated file. No plan alters SQLite or changes a rule.

The report lists additions, removals, renames and changes to policies,
indexes, types and view queries. It marks removed collections/fields as
destructive. A migration candidate is generated only for isolated,
non-destructive changes the planner supports: selected optional field additions
and explicit stable-ID field renames on ordinary base collections without local
rules/indexes. Even then, inspect dependent rules, views, functions, external
clients and indexes before using it. The candidate checks the target collection
and field identity baseline, and throws on drift or an unsafe rename. Other
changes must be written as separately reviewed migrations; no apply control is
provided. The SHA-256 in the report identifies the compared schema, not a
universal database or migration lock.

Review the generated JavaScript, save it as a new named migration and run
`novabase rehearse-migrations` on an isolated copy first. The generated migration
is forward-only; prepare a verified backup or a separately reviewed rollback.
NovaBase's fixture tests a real SQLite rename and verifies the old record value
survives untouched under its new field name.
