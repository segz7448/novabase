# NovaBase

NovaBase is an open source Go backend in a single executable: embedded SQLite database with realtime subscriptions, built-in auth and file storage, an admin dashboard UI and a REST-ish API.

It is a fork of [PocketBase](https://github.com/pocketbase/pocketbase) (v0.40.6 line, `develop` as of 2026-10-23), which was archived on GitHub on 2026-10-26. The original author continues the project at https://ganigeorgiev.com/pocketbase/pocketbase.

## License and attribution

NovaBase is distributed under the MIT License, unchanged. See [LICENSE.md](LICENSE.md): `Copyright (c) 2022 - present, Gani Georgiev`. The original README is kept as [UPSTREAM_README.md](UPSTREAM_README.md) and the upstream changelogs are untouched.

## What is in the box

| Part | What it is | Where |
| --- | --- | --- |
| Core | App, collections, records, hooks, migrations | `core/`, `apis/`, `forms/` |
| Database | Embedded SQLite, realtime subscriptions | `core/`, `tools/` |
| Admin UI | Dashboard, prebuilt and embedded in the binary | `ui/` |
| JS VM | Extend with JavaScript hooks and migrations | `plugins/jsvm/` |
| Migrations | Go and JS migration commands | `plugins/migratecmd/` |
| Example app | The prebuilt executable entry point | `examples/base/main.go` |

## Architecture

```mermaid
flowchart LR
    Client[Web / mobile / CLI client] -->|REST + SSE realtime| API[apis/ router]
    Admin[Admin UI ui/] -->|REST| API
    API --> Core[core/ app, collections, records]
    Core --> DB[(SQLite)]
    Core --> Files[(File storage: local or S3)]
    Hooks[Go hooks and JS VM plugin] --> Core
```

## Run it

Needs Go 1.27+.

```sh
go build -o novabase ./examples/base
./novabase serve
```

The admin UI is served at `http://127.0.0.1:8090/_/`. Data lives in `pb_data/` next to the binary.

## Use it as a Go library

```go
package main

import (
    "log"

    "github.com/segz7448/novabase"
    "github.com/segz7448/novabase/core"
)

func main() {
    app := novabase.New()

    app.OnServe().BindFunc(func(se *core.ServeEvent) error {
        se.Router.GET("/hello", func(re *core.RequestEvent) error {
            return re.String(200, "Hello world!")
        })
        return se.Next()
    })

    if err := app.Start(); err != nil {
        log.Fatal(err)
    }
}
```

## Compatibility notes

| Item | Status |
| --- | --- |
| Go module path | `github.com/segz7448/novabase` |
| Binary name | `novabase` |
| Data directory (`pb_data`), `pb_` names | Unchanged, same as upstream |
| JS and Dart SDKs | Still the upstream PocketBase SDKs, which work against the same API |
| Version | Pre-1.0, no backward compatibility guarantee |

