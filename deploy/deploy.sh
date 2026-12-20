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
    docker compose -f deploy/docker-compose.yml up -d --build
    echo "NovaBase is up: http://localhost:8090/_/"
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
