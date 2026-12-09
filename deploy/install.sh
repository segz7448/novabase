#!/usr/bin/env sh
# NovaBase one-command installer for any Linux VM (Oracle Cloud Always Free, a spare
# server, a Raspberry Pi, ...). It builds NovaBase from source, installs it and
# (when systemd is available) runs it as a service that survives reboots.
#
#   curl -fsSL https://raw.githubusercontent.com/segz7448/novabase/novabase/deploy/install.sh | sudo sh
#
# Options (environment variables):
#   PREFIX=/opt/novabase   install location (binary + data)
#   PORT=8090              HTTP port
#   REPO=https://github.com/segz7448/novabase   source to build
#   BRANCH=novabase        branch to build
#   NO_SERVICE=1           do not create a systemd unit
set -eu

PREFIX="${PREFIX:-/opt/novabase}"
PORT="${PORT:-8090}"
REPO="${REPO:-https://github.com/segz7448/novabase}"
BRANCH="${BRANCH:-novabase}"
GO_VERSION="${GO_VERSION:-1.27.0}"

say() { printf '==> %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

command -v git >/dev/null 2>&1 || die "git is required"
command -v curl >/dev/null 2>&1 || die "curl is required"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

GO="$(command -v go || true)"
if [ -z "$GO" ]; then
  case "$(uname -m)" in
    x86_64|amd64) ARCH=amd64 ;;
    aarch64|arm64) ARCH=arm64 ;;
    *) die "unsupported CPU: $(uname -m)" ;;
  esac
  say "Go not found, fetching Go $GO_VERSION ($ARCH) for the build only"
  curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-${ARCH}.tar.gz" | tar -C "$WORK" -xz
  GO="$WORK/go/bin/go"
fi

say "Fetching source ($REPO, $BRANCH)"
git clone --quiet --depth 1 --branch "$BRANCH" "$REPO" "$WORK/src"

say "Building NovaBase"
( cd "$WORK/src" && CGO_ENABLED=0 "$GO" build -trimpath -ldflags="-s -w" -o "$WORK/novabase" ./examples/base )

mkdir -p "$PREFIX/data"
install -m 0755 "$WORK/novabase" "$PREFIX/novabase"
say "Installed $PREFIX/novabase"

if [ "${NO_SERVICE:-0}" != "1" ] && command -v systemctl >/dev/null 2>&1 && [ "$(id -u)" = "0" ]; then
  id novabase >/dev/null 2>&1 || useradd --system --home "$PREFIX" --shell /usr/sbin/nologin novabase
  chown -R novabase:novabase "$PREFIX/data"
  cat > /etc/systemd/system/novabase.service <<UNIT
[Unit]
Description=NovaBase
After=network.target

[Service]
User=novabase
WorkingDirectory=$PREFIX
ExecStart=$PREFIX/novabase serve --http=0.0.0.0:$PORT --dir=$PREFIX/data
Restart=always
RestartSec=3
LimitNOFILE=4096

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable --now novabase
  say "NovaBase is running as a systemd service on port $PORT"
else
  say "Start it with: $PREFIX/novabase serve --http=0.0.0.0:$PORT --dir=$PREFIX/data"
fi

say "Create your admin account:  $PREFIX/novabase superuser upsert you@example.com 'a-long-password' --dir=$PREFIX/data"
say "Admin UI: http://<server-ip>:$PORT/_/   (open port $PORT in the firewall / cloud security list)"
