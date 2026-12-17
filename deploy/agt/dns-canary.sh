#!/usr/bin/env bash
# Run only in a separate AGT checkout. Does not stop the existing deployment,
# change settings there, or publish a port. No credentials are read or needed.
set -eu
cd "$(dirname "$0")/../.."
if ! command -v go >/dev/null 2>&1 || ! command -v python3 >/dev/null 2>&1; then
  printf '%s\n' 'AGT_CANARY_BLOCKED requires_go_and_python3'
  exit 2
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
arch=$(go env GOARCH)
platform=linux
if [ "$arch" = arm64 ] && [ -x /system/bin/linker64 ]; then
  platform=android
elif [ "$arch" = amd64 ] && [ -x /system/bin/linker64 ]; then
  platform=android
fi
export NOVABASE_ANDROID=1
export PYTHONDONTWRITEBYTECODE=1
printf 'AGT_CANARY_BEGIN target=%s/%s\n' "$platform" "$arch"
GOOS="$platform" GOARCH="$arch" CGO_ENABLED=0 go build -tags nodynamic -o "$work/novabase" ./examples/base
GOOS="$platform" GOARCH="$arch" CGO_ENABLED=0 go build -tags nodynamic -o "$work/probe" ./examples/agt-dns-probe
result=0
"$work/probe" || result=1
python3 examples/local-testing/outbound_dns_smoke.py "$work/novabase" android-auto || result=1
if [ "$result" -eq 0 ]; then
  printf '%s\n' 'AGT_CANARY_PASS no_external_mail_or_helper_used'
else
  printf '%s\n' 'AGT_CANARY_FAIL see_probe_and_smoke_results'
fi
exit "$result"
