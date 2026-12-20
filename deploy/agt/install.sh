#!/bin/sh
# Build a local AGT Android upload bundle from this reviewed NovaBase checkout.
# This does not install anything on a host or create an account.
set -eu
umask 077

die() { printf '%s\n' "$*" >&2; exit 1; }
[ "$#" -eq 1 ] || die 'Usage: sh deploy/agt/install.sh /absolute/path/to/new-output-directory (see deploy/agt/README.md)'
case "$1" in /*) output=$1 ;; *) die 'Use an absolute path for the output directory.' ;; esac
[ ! -e "$output" ] && [ ! -L "$output" ] || die 'Choose a new output directory.'
[ "$(id -u)" != 0 ] || die 'Build the bundle as an ordinary user, without sudo.'
cd "$(dirname "$0")/../.."
[ -f go.mod ] && [ -f deploy/agt/run.sh ] || die 'Run the script from a reviewed NovaBase checkout.'
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
mkdir "$work/novabase"
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go build -mod=readonly -tags nodynamic -trimpath -ldflags='-s -w' -o "$work/novabase/novabase" ./examples/base
cp deploy/agt/run.sh "$work/novabase/run.sh"
chmod 0700 "$work/novabase/novabase" "$work/novabase/run.sh"
tar -C "$work" -czf "$work/novabase-agt-android-arm64.tar.gz" novabase/
# Do not overwrite an earlier bundle or put app data in the upload.
mkdir -m 0700 "$output" || die 'Choose a new output directory.'
mv "$work/novabase-agt-android-arm64.tar.gz" "$output/"
printf 'AGT bundle: %s/novabase-agt-android-arm64.tar.gz\n' "$output"
printf '%s\n' 'Upload it in AGT New Deployment. Use port 8090 and start command: sh ./run.sh 8090'
