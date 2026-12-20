#!/usr/bin/env bash
# Disposable local-only routed Firefox/Chromium media regression.
set -euo pipefail
root=$(cd -- "$(dirname -- "$0")" && pwd -P)
if [[ ${1:-} != --isolated ]]; then
  [[ $# -ge 1 && $# -le 2 ]] || { echo "usage: $0 <built-novabase> [direct|udp|tcp]" >&2; exit 2; }
  binary=$(realpath -- "$1")
  chrome=$(realpath -- "${CHROME_BIN:-$(command -v google-chrome)}")
  firefox=$(realpath -- "${FIREFOX_BIN:?Set FIREFOX_BIN to the Playwright 1.57 Firefox executable}")
  [[ -x $binary && -x $chrome && -x $firefox ]]
  case ${2:-direct} in direct|udp|tcp) ;; *) exit 2;; esac
  umask 077
  lab=$(mktemp -d)
  trap 'rm -rf -- "$lab"' EXIT
  go build -mod=readonly -o "$lab/tls-proxy" "$root/testdata/calls-routed-proxy.go"
  timeout 85s unshare -Urn -- bash "$0" --isolated "$lab" "$binary" "$chrome" "$firefox" "${2:-direct}"
  exit
fi
shift
export LAB=$1
binary=$2 chrome=$3 firefox=$4 mode=$5
umask 077
[[ $(ip -o link show | wc -l) -eq 1 && -z $(ip route show) ]]
# Do not inherit any product or deployment configuration.
for key in "${!NOVABASE_@}" "${!PB_@}"; do unset "$key"; done
pids=()
cleanup() { if ((${#pids[@]})); then kill "${pids[@]}" 2>/dev/null || :; wait 2>/dev/null || :; fi; }
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
ip link set lo up
sysctl -qw net.ipv4.ip_forward=1
# The SFU must use a non-private advertised candidate. The former 6to4
# anycast prefix is used only inside this network; the router has no uplink.
server_addr=192.88.99.18
export CALLS_FIXTURE_SERVER=$server_addr
router_ns=$(readlink /proc/self/ns/net)
for role in srv chrome firefox; do
  unshare -n -- sleep 120 &
  pid=$!
  pids+=("$pid")
  for _ in {1..50}; do
    [[ $(readlink "/proc/$pid/ns/net") != "$router_ns" ]] && break
    sleep .02
  done
  ns=$(readlink "/proc/$pid/ns/net")
  [[ $ns != "$router_ns" ]]
  case $role in
    srv) server_pid=$pid; gateway=192.88.99.17; address=$server_addr;;
    chrome) chrome_pid=$pid; gateway=10.77.1.1; address=10.77.1.2;;
    firefox) firefox_pid=$pid; gateway=10.77.2.1; address=10.77.2.2;;
  esac
  ip link add "router-$role" type veth peer name "client-$role"
  ip addr add "$gateway/24" dev "router-$role"
  ip link set "router-$role" up
  ip link set "client-$role" netns "$pid"
  nsenter -t "$pid" -n ip link set lo up
  nsenter -t "$pid" -n ip addr add "$address/24" dev "client-$role"
  nsenter -t "$pid" -n ip link set "client-$role" up
  nsenter -t "$pid" -n ip route add default via "$gateway"
  printf 'namespace %s %s at %s via %s\n' "$role" "$ns" "$address" "$gateway"
done
[[ -z $(ip route show default) && -z $(ip -6 route show default) ]]
if ip route get 198.51.100.1 >/dev/null 2>&1; then echo 'fixture has external egress' >&2; exit 1; fi
export NOVABASE_CALLS=1 NOVABASE_CALLS_BIND_IP=$server_addr NOVABASE_CALLS_ADVERTISE_IP=$server_addr \
  NOVABASE_CALLS_TURN_HOST=$server_addr NOVABASE_CALLS_MEDIA_PORT=23400 NOVABASE_CALLS_TURN_PORT=23478 \
  NOVABASE_CALLS_RELAY_MIN=23500 NOVABASE_CALLS_RELAY_MAX=23627
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj '/CN=isolated test' \
  -addext "subjectAltName=IP:$server_addr" -keyout "$LAB/key.pem" -out "$LAB/cert.pem" > "$LAB/cert.log" 2>&1
mkdir -p "$LAB/public"
printf '%s\n' '<!doctype html><title>Isolated NovaBase Calls test</title><h1>Isolated NovaBase Calls test</h1>' > "$LAB/public/index.html"
export FIXTURE_PASSWORD=$(openssl rand -hex 22)
opts=(--dir "$LAB/data" --publicDir "$LAB/public" --hooksWatch=false)
nsenter -t "$server_pid" -n "$binary" superuser upsert calls-admin@example.test "$FIXTURE_PASSWORD" "${opts[@]}" > "$LAB/bootstrap.log"
nsenter -t "$server_pid" -n "$binary" serve "${opts[@]}" --http 127.0.0.1:8090 > "$LAB/server.log" 2>&1 &
pids+=("$!")
nsenter -t "$server_pid" -n "$LAB/tls-proxy" "$server_addr:8443" "$LAB/cert.pem" "$LAB/key.pem" > "$LAB/proxy.log" 2>&1 &
pids+=("$!")
for _ in {1..60}; do
  curl --silent --fail --noproxy '*' --cacert "$LAB/cert.pem" "https://$server_addr:8443/api/health" > "$LAB/health.json" && break
  sleep .1
 done
grep -q '200' "$LAB/health.json" || { tail -20 "$LAB/server.log"; exit 1; }
for pid in "$chrome_pid" "$firefox_pid"; do
  nsenter -t "$pid" -n curl --silent --fail --noproxy '*' --cacert "$LAB/cert.pem" "https://$server_addr:8443/api/health" > "$LAB/health-$pid.json"
  grep -q '200' "$LAB/health-$pid.json"
done
printf '#!/usr/bin/env bash\nexec nsenter -t %q -n %q "$@"\n' "$chrome_pid" "$chrome" > "$LAB/chromium"
printf '#!/usr/bin/env bash\nexec nsenter -t %q -n %q "$@"\n' "$firefox_pid" "$firefox" > "$LAB/firefox"
chmod 700 "$LAB/chromium" "$LAB/firefox"
export NODE_EXTRA_CA_CERTS="$LAB/cert.pem" NO_PROXY='*' no_proxy='*'
node "$root/calls_routed_browser.mjs" "$mode"
