# Policy test matrix

Use **Studio → Policy tests** to open, edit, run and save a matrix as JSON. To
run the same matrix in CI, include a top-level `schema` array from your
collection schema export, commit the synthetic test JSON and run:

```sh
./novabase policy-test examples/local-testing/policy-matrix/notes.json
```

The command returns a JSON report and exits nonzero if an assertion fails. In
Studio an omitted schema uses the saved collection definitions from this
instance. You can also include a draft schema in the JSON to test prospective
changes. Studio won't apply schema changes or write fixtures to app data.

A temporary SQLite instance imports only collection definitions, then creates
synthetic fixture users and records. Cases go through the same core CRUD
router, normal permission checks and record serialization that apps use. An
authenticated subject gets a temporary server-signed token only inside the
runner. Real tokens, OAuth credentials and records are not copied, nor are
production hooks, custom routes, settings or file contents. Do not use this
as the only check for custom JS/Go hooks or authentication flows. Reports do
not dump record bodies or tokens.

| Matrix key | Meaning |
| --- | --- |
| `schema` | Collection export array. Required for CLI, optional in Studio. |
| `subjects` | Synthetic auth users: `{name, collection, id, values}`. Use `guest` without a subject. |
| `fixtures` | Synthetic base records: `{collection, id, values}`. Seed related records in dependency order. |
| `cases` | Ordered cases: `{name, as, collection, method, id?, body?, status, ids?, fields?, absent?}`. |

`GET` without `id` lists records. `ids` asserts the *entire* visible fixture
set, including an empty set; order does not matter. Other case types can assert
exact top-level `fields` or that `absent` fields are not serialized. `POST`
creates a record; `PATCH` and `DELETE` require a record ID. Cases are executed in
order and share the disposable database so earlier successful changes affect
later assertions. Include both allowed and denied cases so a broken fixture
cannot accidentally pass every deny test.

Limits: 512 KiB matrix, 100 usable collections, 12 subjects, 100 seed records,
150 cases, two parallel runs, 30-second request context. Keep schema and fixture
inputs trusted, inspect them before use, and do not put real credentials or
customer records in the file.
