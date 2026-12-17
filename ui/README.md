NovaBase Superuser dashboard UI
======================================================================

This is the NovaBase Superuser dashboard UI (built with Shablon and Vite).

Although it could be used independently, it is intended to be embedded and extended
as part of the NovaBase app executable (hence the `dist` directory and `embed.go` file).

> [!WARNING]
> The UI kit and extension APIs are internal and may change.

## Development

Download the repository and run the appropriate console commands:

```sh
# install dependencies
npm install

# start a dev server with hot reload at localhost:5173
npm run dev

# or generate production ready bundle in dist/ directory
npm run build
```

## Dashboard browser smoke test

After rebuilding the UI, build the local NovaBase example with `go build -o /tmp/novabase-ui-test ./examples/base` from the repository root. From `ui`, run:

```sh
CHROME_BIN=/usr/bin/google-chrome npm run test:dashboard -- /tmp/novabase-ui-test /tmp/novabase-ui-screenshots
```

The last argument is optional. The test starts its own loopback server and temporary database, creates synthetic records, signs in, opens each Studio route and the classic admin routes, and checks the keyboard page finder and phone layout. It does not connect to an existing NovaBase deployment.
