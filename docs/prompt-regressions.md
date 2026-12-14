# Prompt regression tests

Use **Studio > Extend > Prompt tests** to save a suite against an existing prompt, load a saved revision, compare pinned versions, and see recent runs. The runner works entirely locally in NovaBase without a model server or API key. It does not promote versions and a replay pass does not show how a live model would respond.

A suite has 1–50 named cases. Each case supplies optional scalar `vars`, an exact `renderEquals` assertion and/or `renderContains` assertions, or a `responseSchema` and matching `replay` fixtures. A replay key must be the lower-case SHA-256 of the actual rendered UTF-8 prompt. A changed render with no matching replay fails, even if the previous response would satisfy the new schema. To obtain the digest, call the existing pinned prompt render API, then hash its `text` field exactly (without adding a newline). Keep fixtures synthetic. Studio superusers who can load a suite can see its inputs and recorded responses.

```json
{
  "cases": [
    {"name": "expected_format", "vars": {"who": "world"}, "renderContains": ["Hello world"]}
  ]
}
```

A replay schema supports object `properties`, `required`, `additionalProperties` (boolean), array `items`, and the primitive types `string`, `number`, `integer`, `boolean` and `null`. This is an explicitly limited schema format. Unsupported keywords such as `$ref`, regexes, and combinators are rejected, never fetched or silently ignored. Suites are capped at 512 KB and responses at 64 KB per replay. Candidate and baseline are evaluated against the same revision and are reported separately. The candidate's pass/fail is the run status. Reports store case names and failure codes, not the rendered prompts or replay responses.

All regression endpoints require a superuser token. Use `POST /api/novabase/prompt-regressions/{name}/suites` to save a new immutable revision and `GET .../suites/{revision}` to inspect one. `POST .../run` accepts `{"suiteRevision":1,"candidate":2,"baseline":1}`. Omit the baseline to run a single version. CI should check `.passed` and fail its step when false (for example, pipe a successful HTTP response to `jq -e '.passed == true'`). Test failures return a valid report with `.passed: false`; transport or configuration errors return a non-2xx response. `GET .../runs` retrieves the newest 20 reports, with up to 100 retained per prompt.
