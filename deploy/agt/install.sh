#!/data/data/com.termux/files/usr/bin/bash
# NovaBase one-click install for Android (Termux). Run inside Termux:
#   curl -fsSL https://raw.githubusercontent.com/segz7448/novabase/novabase/deploy/agt/install.sh | bash
# Optional environment:
#   NB_ADMIN_EMAIL, NB_ADMIN_PASSWORD  superuser to create (password is generated and printed if not set)
#   NB_PORT        port to listen on (default 8090)
#   NB_REF         git branch or tag to build (default novabase)
#   NB_DIR         install directory (default $HOME/novabase)
set -euo pipefail

NB_REF="${NB_REF:-novabase}"
NB_PORT="${NB_PORT:-8090}"
NB_DIR="${NB_DIR:-$HOME/novabase}"
NB_ADMIN_EMAIL="${NB_ADMIN_EMAIL:-admin@novabase.local}"
PREFIX_DIR="${PREFIX:-/usr}"

say() { printf '\033[1;36m[novabase]\033[0m %s\n' "$*"; }
die() { printf '\033[1;31m[novabase] %s\033[0m\n' "$*" >&2; exit 1; }

case "$(uname -m)" in
  aarch64|arm64|armv8l|x86_64) ;;
  *) die "Unsupported CPU $(uname -m). NovaBase needs a 64-bit device (arm64 or x86_64)." ;;
esac

# 1. packages
if command -v pkg >/dev/null 2>&1; then
  say "Installing packages (git, golang, termux-services)"
  pkg update -y >/dev/null 2>&1 || true
  pkg install -y git golang termux-services >/dev/null
else
  command -v git >/dev/null && command -v go >/dev/null || die "Install git and Go first (this script expects Termux's pkg)."
fi

# 2. source
mkdir -p "$NB_DIR"
if [ -d "$NB_DIR/src/.git" ]; then
  say "Updating source"
  git -C "$NB_DIR/src" fetch --depth 1 origin "$NB_REF"
  git -C "$NB_DIR/src" checkout -q FETCH_HEAD
else
  say "Downloading source"
  git clone --depth 1 --branch "$NB_REF" https://github.com/segz7448/novabase.git "$NB_DIR/src"
fi

# 3. build (pure Go, no C compiler or platform image codec needed)
say "Building (first build takes several minutes on a phone)"
( cd "$NB_DIR/src" && CGO_ENABLED=0 go build -tags nodynamic -o "$NB_DIR/novabase" ./examples/base )
[ -x "$NB_DIR/novabase" ] || die "Build did not produce a binary."
"$NB_DIR/novabase" --version

# 4. superuser
mkdir -p "$NB_DIR/pb_data"
if [ ! -f "$NB_DIR/.admin_created" ]; then
  if [ -z "${NB_ADMIN_PASSWORD:-}" ]; then
    NB_ADMIN_PASSWORD="$(head -c 18 /dev/urandom | base64 | tr -d '/+=' | head -c 20)"
    GENERATED=1
  fi
  "$NB_DIR/novabase" superuser upsert "$NB_ADMIN_EMAIL" "$NB_ADMIN_PASSWORD" --dir="$NB_DIR/pb_data" >/dev/null
  touch "$NB_DIR/.admin_created"; chmod 600 "$NB_DIR/.admin_created"
fi

# 5. service (termux-services/runit), falls back to a start script
RUN="$NB_DIR/run.sh"
cat > "$RUN" <<RUNEOF
#!/data/data/com.termux/files/usr/bin/bash
cd "$NB_DIR"
exec "$NB_DIR/novabase" serve --http=0.0.0.0:$NB_PORT --dir="$NB_DIR/pb_data"
RUNEOF
chmod +x "$RUN"

SVC="$PREFIX_DIR/var/service/novabase"
if [ -d "$PREFIX_DIR/var/service" ]; then
  mkdir -p "$SVC/log"
  printf '#!/data/data/com.termux/files/usr/bin/sh\nexec %s 2>&1\n' "$RUN" > "$SVC/run"
  chmod +x "$SVC/run"
  ln -sf "$PREFIX_DIR/share/termux-services/svlogger" "$SVC/log/run" 2>/dev/null || true
fi

command -v termux-wake-lock >/dev/null 2>&1 && termux-wake-lock || true

IP="$(ifconfig 2>/dev/null | awk '/inet / && $2 != "127.0.0.1" {print $2; exit}')"
say "Done."
echo
echo "  Start now:      sv-enable novabase   (or: $RUN)"
echo "  Admin UI:       http://${IP:-<phone-ip>}:$NB_PORT/_/"
echo "  Local only:     http://127.0.0.1:$NB_PORT/_/"
echo "  Admin email:    $NB_ADMIN_EMAIL"
[ "${GENERATED:-0}" = 1 ] && echo "  Admin password: $NB_ADMIN_PASSWORD   (shown once, change it in the UI)"
echo "  Data:           $NB_DIR/pb_data"
echo "  Keep it alive:  Android Settings > Apps > Termux > Battery > Unrestricted"
