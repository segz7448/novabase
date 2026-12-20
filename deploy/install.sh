#!/bin/sh
# Run a reviewed copy of this installer as the ordinary account that will run NovaBase.
# Usage: sh deploy/install.sh novabase-vX.Y.Z EXPECTED_ARCHIVE_SHA256
# The digest must come from a trusted release record verified separately from the download.
set -eu
umask 077

say() { printf '==> %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

[ "$(id -u)" != 0 ] || die 'Do not run under root or sudo; use a dedicated non-root account.'
[ "$#" -eq 2 ] || die 'usage: sh deploy/install.sh novabase-vX.Y.Z EXPECTED_ARCHIVE_SHA256'
tag=$1
sha=$2
case "$tag" in *[!a-z0-9.-]*) die 'Invalid release tag.' ;; esac
printf '%s\n' "$tag" | LC_ALL=C grep -Exq 'novabase-v(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})' || die 'A full, exact NovaBase release tag is required.'
[ "${#sha}" -eq 64 ] || die 'An independently trusted 64-digit SHA-256 is required.'
case "$sha" in *[!0123456789abcdefABCDEF]*) die 'Invalid SHA-256.' ;; esac
sha=$(printf '%s' "$sha" | tr 'A-F' 'a-f')
version=${tag#novabase-v}
# The public releases through 0.1.3 still use the legacy setup and updater.
case "$version" in 0.0.*|0.1.[0-3]) die 'Choose a newer, verified release that includes the security fixes.' ;; esac

[ "$(uname -s)" = Linux ] || die 'This installer is for Linux only.'
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  armv7l) arch=armv7 ;;
  s390x|ppc64le) arch=$(uname -m) ;;
  *) die 'No release archive is defined for this CPU.' ;;
esac
for program in curl sha256sum unzip mktemp mkdir chmod ln rm cp dirname; do
  command -v "$program" >/dev/null 2>&1 || die "$program is required."
done

prefix=${NOVABASE_PREFIX:-${HOME:?HOME must be set}/.local/novabase}
case "$prefix" in /*) ;; *) die 'NOVABASE_PREFIX must be an absolute path.' ;; esac
# New installs only; do not clobber data, existing executables or service definitions.
[ ! -e "$prefix" ] && [ ! -L "$prefix" ] || die 'Install directory already exists. See the manual upgrade instructions.'
archive="novabase_${version}_linux_${arch}.zip"
url="https://github.com/segz7448/novabase/releases/download/$tag/$archive"
work=$(mktemp -d)
cleanup() { rm -rf -- "$work"; }
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

say "Downloading $archive from the NovaBase release repository"
# -q must be first so per-user curl defaults cannot weaken transport settings.
curl -q --fail --silent --show-error --location --max-redirs 5 --proto '=https' --proto-redir '=https' \
  --connect-timeout 15 --max-time 300 --max-filesize 268435456 --output "$work/$archive" "$url"
( cd "$work" && printf '%s  %s\n' "$sha" "$archive" | sha256sum --check --strict --status ) || die 'Archive SHA-256 did not match. Nothing was installed.'

# Extract one exact member to a regular file, without extracting any archive paths.
[ "$(unzip -Z -1 "$work/$archive" novabase)" = novabase ] || die 'Expected exactly one novabase executable in the archive.'
unzip -p "$work/$archive" novabase > "$work/novabase"
[ -s "$work/novabase" ] || die 'The release executable is empty.'
chmod 0700 "$work/novabase"

mkdir -p -- "$(dirname -- "$prefix")"
mkdir -m 0700 -- "$prefix" || die 'Could not create a new private install directory.'
# Stage the file on the final filesystem; never expose a partly written executable.
mkdir -m 0700 -- "$prefix/data"
cp -- "$work/novabase" "$prefix/.novabase.install"
chmod 0700 "$prefix/.novabase.install"
ln -T -- "$prefix/.novabase.install" "$prefix/novabase"
rm -- "$prefix/.novabase.install"

say "Installed the verified $tag executable in $prefix. Nothing was started."
say 'From that directory, create the first administrator as the same non-root account:'
printf '    ./novabase --dir=./data superuser create you@example.com\n'
say 'Then start NovaBase on loopback:'
printf '    ./novabase --dir=./data serve --http=127.0.0.1:8090\n'
say 'Studio on this machine: http://127.0.0.1:8090/_/'
say 'Keep port 8090 private. For public traffic, use an HTTPS reverse proxy to loopback.'
