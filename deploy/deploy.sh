#!/usr/bin/env sh
# One command to deploy NovaBase to a free host.
#   ./deploy/deploy.sh fly      Fly.io (needs flyctl and a Fly account)
#   ./deploy/deploy.sh docker   local or any Docker host
#   ./deploy/deploy.sh vm TAG SHA256  installs a verified Linux release
#   ./deploy/deploy.sh render   prints the one-click Render link
set -eu
cd "$(dirname "$0")/.."

case "${1:-}" in
  fly)
    printf '%s\n' 'Use the repository-root Dockerfile; check Fly volume ownership before upgrading (docs/docker.md).'
    command -v flyctl >/dev/null 2>&1 || { echo "Install flyctl first: https://fly.io/docs/flyctl/install/"; exit 1; }
    APP="${APP:-novabase-$(head -c4 /dev/urandom | od -An -tx1 | tr -d ' \n')}"
    sed "s/^app = .*/app = \"$APP\"/" deploy/fly.toml > fly.deploy.toml
    flyctl apps create "$APP" || true
    flyctl volumes create novabase_data --size 1 --app "$APP" --yes || true
    flyctl deploy --config fly.deploy.toml --app "$APP" --remote-only
    rm -f fly.deploy.toml
    echo "Deployed: https://$APP.fly.dev/_/"
    ;;
  docker)
    # Older Docker Engines do not reliably isolate loopback publications.
    engine_version=$(docker version --format '{{.Server.Version}}')
    engine_major=${engine_version%%.*}
    case "$engine_major" in ''|*[!0-9]*) echo 'Could not verify the Docker Engine version.' >&2; exit 1 ;; esac
    [ "$engine_major" -ge 28 ] || { echo 'Docker Engine 28.0 or later is required for loopback-only publication.' >&2; exit 1; }
    docker compose -f deploy/docker-compose.yml up -d --build
    echo "NovaBase is up: http://127.0.0.1:8090/_/"
    ;;
  vm)
    shift
    exec sh deploy/install.sh "$@"
    ;;
  render)
    echo "Open: https://render.com/deploy?repo=https://github.com/segz7448/novabase"
    echo "(free plan has no persistent disk: demo only)"
    ;;
  *)
    echo "usage: $0 fly|docker|render or $0 vm TAG SHA256" >&2
    exit 2
    ;;
esac
