#!/bin/sh
# Start inside the AGT deployment's own working directory.
set -eu
umask 077

die() { printf '%s\n' "$*" >&2; exit 1; }
[ "$(id -u)" != 0 ] || die 'NovaBase must run under an ordinary AGT deployment account.'
[ "$#" -le 2 ] || die 'Usage: sh ./run.sh [port [data-directory]]'
port=${1:-8090}
case "$port" in ''|0*|*[!0-9]*) die 'Use a numeric port from 1024 to 65535.' ;; esac
[ "${#port}" -le 5 ] && [ "$port" -ge 1024 ] && [ "$port" -le 65535 ] || die 'Use a numeric port from 1024 to 65535.'
data=${2:-./pb_data}
if [ "$#" -gt 1 ]; then
    # An explicit directory refers to an existing deployment, not a new database.
    [ -f "$data/data.db" ] || die 'The existing NovaBase data.db was not found at the configured path.'
else
    mkdir -p "$data"
fi
[ -d "$data" ] && [ -w "$data" ] || die 'NovaBase needs a writable data directory.'
exec ./novabase serve --http="127.0.0.1:$port" --dir="$data"
