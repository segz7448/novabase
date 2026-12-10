# OpenAPI export and CI checks

Export a collection schema JSON array from Studio's **Settings > Export
collections**. Use the app's version-controlled schema export, or generate a
fresh export from the build being tested. You do not need to start the server
or copy a live database to run the following commands:

```sh
novabase openapi export --collections pb_schema.json --version-label 1.0.0 > openapi-v1.json
novabase openapi export --collections pb_schema-next.json --version-label 1.1.0 > openapi-next.json
novabase openapi check --baseline openapi-v1.json openapi-next.json
```

Commit your reviewed baseline and make `openapi check` a CI command. Keep the
baseline on its release version until you've approved the next contract.
The check exits nonzero for removed routes and fields, changed field definitions,
and newly required inputs. It permits added routes and optional fields. It errs
on the side of asking for review; it can flag a constraint change even if that
particular change is compatible for your app.

The export covers JSON record CRUD for non-system collections with configured
API rules. It does not change permission checks or say who can access a route.
It leaves out the rule expressions, hidden response fields, auth/password flows,
multipart uploads, field modifiers, expansion, SDK-only types and plugin routes.
Review changes to policies, app behavior, and those other parts of the API
separately. Review any schema or contract before sharing it externally.
