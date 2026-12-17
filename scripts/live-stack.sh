#!/usr/bin/env bash
# Bring up (or tear down) the tailnet side of the live notification test: the
# collector's tailscale node, one fixture node per check, a TLS endpoint with
# a self-signed certificate, a DNS responder on the LAN router, and a local
# webhook receiver. `up` also writes a demo config that uses every check kind,
# a route, the UI, a webhook sink and a heartbeat; `collector` starts
# tail-watch on it. No scenario runs. See
# docs/contributing/live-notification-test.md. Credentials come from the pulumi
# env in TAIL_WATCH_PULUMI_ENV (default tailscale-phase-2/tailscale).
#
# TS_FX_TLS_DAYS (default 10) sets how long the fixture certificate is valid, so a
# smaller value trips the demo's tls:8443|7d|warn tier.
#
# Set TAIL_WATCH_LIVE_SETEC=1 to add a setec server (--dev mode) as another
# tailnet node, tagged TAIL_WATCH_LIVE_SETEC_TAG (default tag:secrets), and to turn
# on MagicDNS in the collector's tailscale node so it can resolve the server's
# name. The policy needs the grants in cmd/tail-watch/testdata/snippet.hujson.
#
# Set TAIL_WATCH_LIVE_MUTUAL=1 (with TAIL_WATCH_LIVE_TAG=tag:monitor) to add a second
# collector node, <project>-peer, for docs/how-to/watch-the-watcher.md. It has tailnet DNS
# on, as does the first collector's node.
#
#   scripts/live-stack.sh up         create ephemeral nodes, write the demo config
#   scripts/live-stack.sh collector  (re)build and start tail-watch on that config
#   scripts/live-stack.sh compose …  run docker compose on this stack (logs, exec, pause)
#   scripts/live-stack.sh down       remove the containers and this stack's devices
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PROJECT="${TAIL_WATCH_LIVE_PROJECT:-tail-watch-live-stack}"
OUT="${TAIL_WATCH_LIVE_DIR:-${TMPDIR:-/tmp}/$PROJECT}"
ENVNAME="${TAIL_WATCH_PULUMI_ENV:-tailscale-phase-2/tailscale}"
FILES=(-f "$ROOT/examples/compose.yaml" -f "$ROOT/cmd/tail-watch/testdata/compose.live-notify.yaml")
SERVICES=(fx-icmp fx-tsping fx-tcp fx-http lan-router fx-tls fx-dns receiver)
TLS_DAYS="${TS_FX_TLS_DAYS:-10}"

creds() {
  pulumi env open "$ENVNAME" --format json | python3 -c '
import json,sys
t=json.load(sys.stdin)["tailscale"]
print(t["apiKey"]); print(t["tailnet"])'
}

api() { curl -fsS -K <(printf 'user = "%s:"\n' "$APIKEY") -H 'Content-Type: application/json' "$@"; }

mint_key() {
  api -X POST "https://api.tailscale.com/api/v2/tailnet/$TAILNET/keys" \
    -d '{"capabilities":{"devices":{"create":{"reusable":false,"ephemeral":true,"preauthorized":true'"${1:+,\"tags\":[\"$1\"]}"'}}},"expirySeconds":900}' |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["key"])'
}

compose() {
  docker compose --project-name "$PROJECT" "${FILES[@]}" "$@"
}

# Placeholders for the variables compose requires, for commands that only act on
# containers that already exist.
stack_env() {
  export TS_FX_PREFIX="$PROJECT" TS_KEY_ICMP=x TS_KEY_TSPING=x TS_KEY_TCP=x TS_KEY_HTTP=x TS_KEY_LAN=x TS_AUTHKEY=x
  export TAIL_WATCH_CONFIG_FILE="${TAIL_WATCH_CONFIG_FILE:-$OUT/tail-watch.yaml}" TS_FX_TLS_DIR="$OUT/tls"
  export TAIL_WATCH_PEER_CONFIG_FILE="${TAIL_WATCH_PEER_CONFIG_FILE:-$OUT/tail-watch-peer.yaml}"
  if [ -z "${SETEC_BIN:-}" ] && [ -x "$OUT/bin/setec" ]; then
    export SETEC_BIN="$OUT/bin/setec"
  fi
  if [ -z "${DNS_FIXTURE_BIN:-}" ] && [ -x "$OUT/bin/dns-fixture" ]; then
    export DNS_FIXTURE_BIN="$OUT/bin/dns-fixture"
  fi
  if [ -z "${TS_FX_DNS_DIR:-}" ] && [ -f "$OUT/dns/zone.txt" ]; then
    export TS_FX_DNS_DIR="$OUT/dns"
  fi
}

# A fixture's Tailscale IPv4 address, waiting up to 60s for the node to get one.
fixture_ip() {
  local ip
  for _ in $(seq 1 30); do
    ip="$(compose exec --no-TTY "$1" tailscale ip -4 2>/dev/null | head -1)" || ip=""
    [ -n "$ip" ] && { echo "$ip"; return 0; }
    sleep 2
  done
  echo "$1 has no Tailscale address after 60s" >&2
  return 1
}

# The fx-tls endpoint: nginx with a self-signed certificate that expires in
# TLS_DAYS days, so the tls: windows in the demo config are easy to trip.
# /admin is 302, /private is 401, and /needs-header is 200 only when
# X-Tail-Watch-Probe is demo.
write_tls_fixture() {
  local dir="$OUT/tls"
  mkdir -p "$dir"
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes \
    -days "$TLS_DAYS" -subj "/CN=$PROJECT-http" \
    -keyout "$dir/key.pem" -out "$dir/cert.pem" 2>/dev/null
  cat >"$dir/nginx.conf" <<'EOF_NGINX'
worker_processes 1;
pid /tmp/nginx.pid;
error_log /dev/stderr warn;
events {}
http {
  access_log off;
  server {
    listen 8443 ssl;
    ssl_certificate /etc/nginx/fixture/cert.pem;
    ssl_certificate_key /etc/nginx/fixture/key.pem;
    location / { return 200 "tail-watch-ok"; }
    location = /admin { return 302 /login; }
    location = /private { return 401 "auth required"; }
    location = /needs-header {
      if ($http_x_tail_watch_probe != "demo") { return 403; }
      return 200 "header-ok";
    }
  }
}
EOF_NGINX
  export TS_FX_TLS_DIR="$dir"
}

# MagicDNS name of a fixture, trailing dot removed.
fixture_fqdn() {
  compose exec --no-TTY "$1" tailscale status --json | python3 -c '
import json,sys
name=json.load(sys.stdin)["Self"]["DNSName"]
print(name[:-1] if name.endswith(".") else name)
'
}

# The DNS responder on :53 in lan-router's namespace. The zone file is re-read
# on every query, so editing it changes the next answer.
write_dns_fixture() {
  mkdir -p "$OUT/dns" "$OUT/bin"
  (
    cd "$ROOT"
    CGO_ENABLED=0 GOOS=linux go build -o "$OUT/bin/dns-fixture" ./cmd/tail-watch/testdata/dns-fixture
  )
  cat >"$OUT/dns/zone.txt" <<'EOF'
nas.corp.test A 10.10.53.20
nas.corp.test AAAA fd00:10:10:53::20
EOF
  export DNS_FIXTURE_BIN="$OUT/bin/dns-fixture" TS_FX_DNS_DIR="$OUT/dns"
}

# The demo config in cmd/tail-watch/testdata/live-stack-demo.yaml, with the
# fixtures' addresses filled in. TestLiveStackDemoConfig loads the template.
write_demo_config() {
  local lan http tcp fqdn
  lan="$(fixture_ip lan-router)"
  http="$(fixture_ip fx-http)"
  tcp="$(fixture_ip fx-tcp)"
  fqdn="$(fixture_fqdn lan-router)"
  sed -e "s/@LAN_IP@/$lan/g" -e "s/@HTTP_IP@/$http/g" -e "s/@TCP_IP@/$tcp/g" \
    -e "s/@LAN_FQDN@/$fqdn/g" \
    "$ROOT/cmd/tail-watch/testdata/live-stack-demo.yaml" >"$TAIL_WATCH_CONFIG_FILE"
}

ui_url() {
  local id
  id="$(compose ps --quiet tailscale)"
  [ -n "$id" ] || return 0
  printf 'http://%s:9109/ui/\n' "$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$id")"
}

devices() {
  api "https://api.tailscale.com/api/v2/tailnet/$TAILNET/devices?fields=all"
}

load_creds() {
  local out
  out="$(creds)"
  APIKEY="$(sed -n 1p <<<"$out")"
  TAILNET="$(sed -n 2p <<<"$out")"
}

up() {
  load_creds
  mkdir -p "$OUT"
  export TS_FX_PREFIX="$PROJECT"
  export TS_HOSTNAME="$PROJECT"
  export TS_AUTHKEY TS_KEY_ICMP TS_KEY_TSPING TS_KEY_TCP TS_KEY_HTTP TS_KEY_LAN
  local services=("${SERVICES[@]}")
  if [ -n "${TAIL_WATCH_LIVE_SETEC:-}" ]; then
    export TS_KEY_SETEC SETEC_BIN TS_LIVE_ACCEPT_DNS=true
    TS_KEY_SETEC="$(mint_key "${TAIL_WATCH_LIVE_SETEC_TAG:-tag:secrets}")"
    SETEC_BIN="$("$ROOT/scripts/build-setec.sh" "$OUT/bin")"
    services+=(setec)
  fi
  # TAIL_WATCH_LIVE_TAG defaults to untagged; set it to tag:monitor once the policy
  # in cmd/tail-watch/testdata/snippet.hujson is merged.
  if [ -n "${TAIL_WATCH_LIVE_MUTUAL:-}" ]; then
    [ -n "${TAIL_WATCH_LIVE_TAG:-}" ] || { echo "TAIL_WATCH_LIVE_MUTUAL needs TAIL_WATCH_LIVE_TAG: only a tagged node can host a Service" >&2; exit 2; }
    export TS_KEY_PEER TAIL_WATCH_PEER_CONFIG_FILE="$OUT/tail-watch-peer.yaml" TS_LIVE_ACCEPT_DNS=true
    TS_KEY_PEER="$(mint_key "$TAIL_WATCH_LIVE_TAG")"
    : >"$TAIL_WATCH_PEER_CONFIG_FILE"
    chmod 0644 "$TAIL_WATCH_PEER_CONFIG_FILE"
    services+=(tailscale-peer)
  fi
  TS_AUTHKEY="$(mint_key "${TAIL_WATCH_LIVE_TAG:-}")"
  TS_KEY_ICMP="$(mint_key)"
  TS_KEY_TSPING="$(mint_key)"
  TS_KEY_TCP="$(mint_key)"
  TS_KEY_HTTP="$(mint_key)"
  TS_KEY_LAN="$(mint_key)"
  export TAIL_WATCH_CONFIG_FILE="$OUT/tail-watch.yaml"
  : >"$TAIL_WATCH_CONFIG_FILE"
  chmod 0644 "$TAIL_WATCH_CONFIG_FILE"
  write_tls_fixture
  write_dns_fixture
  compose up --detach --wait --wait-timeout 120 tailscale "${services[@]}"

  local id
  for _ in $(seq 1 30); do
    id="$(devices | python3 -c '
import json,sys
want=sys.argv[1].lower()
for d in json.load(sys.stdin)["devices"]:
    if d["hostname"].lower()==want: print(d["id"])' "$PROJECT-lan")"
    [ -n "$id" ] && break
    sleep 2
  done
  [ -n "$id" ] || { echo "lan router never registered" >&2; exit 1; }
  api -X POST "https://api.tailscale.com/api/v2/device/$id/routes" -d '{"routes":["10.10.53.0/24"]}' >/dev/null

  echo "tailnet nodes (project $PROJECT):"
  for s in tailscale "${services[@]}"; do
    case "$s" in fx-tls | fx-dns | receiver | setec) continue ;; esac
    printf '  %-10s %s\n' "$s" "$(fixture_ip "$s")"
  done
  echo "LAN target behind lan-router: 10.10.53.1"
  echo "DNS fixture: nas.corp.test on 10.10.53.1 port 53; edit $OUT/dns/zone.txt (read again on each query)"
  echo "TLS endpoint: fx-http's address, port 8443 (self-signed, expires in $TLS_DAYS days)"
  write_demo_config
  if [ -n "${TAIL_WATCH_LIVE_SETEC:-}" ]; then
    echo "setec server: https://$PROJECT-setec.<tailnet>.ts.net (first request may take 30s for a certificate)"
    echo "seed a secret: scripts/live-stack.sh compose run --rm --no-deps setec-cli -c 'printf %s VALUE | /setec -s URL put NAME'"
  fi
  echo
  echo "Demo config: $TAIL_WATCH_CONFIG_FILE"
  echo "Start the collector on it with: scripts/live-stack.sh collector"
  if [ -n "${TAIL_WATCH_LIVE_MUTUAL:-}" ]; then
    echo "Second collector (node $PROJECT-peer): write $TAIL_WATCH_PEER_CONFIG_FILE, then"
    echo "  scripts/live-stack.sh compose up -d --no-deps tail-watch-peer"
  fi
  echo "Tear down with: scripts/live-stack.sh down"
}

# Rebuilds the image from this checkout, so code changes are picked up. The sink
# and heartbeat in the demo config post to the receiver service.
collector() {
  stack_env
  [ -s "$TAIL_WATCH_CONFIG_FILE" ] || { echo "no config at $TAIL_WATCH_CONFIG_FILE; run up first" >&2; exit 1; }
  export OPS_WEBHOOK_URL=http://127.0.0.1:9200/hook HEARTBEAT_URL=http://127.0.0.1:9200/beat
  compose up --detach --no-deps --build --force-recreate tail-watch
  echo "UI: $(ui_url)"
  echo "Logs: scripts/live-stack.sh compose logs -f tail-watch"
  echo "Alerts the receiver got: scripts/live-stack.sh compose exec receiver cat /tmp/events.log"
}

down() {
  load_creds
  stack_env
  compose down --volumes --remove-orphans || true
  devices | python3 -c '
import json,sys
p=sys.argv[1].lower()
for d in json.load(sys.stdin)["devices"]:
    h=d["hostname"].lower()
    if h==p or h.startswith(p+"-"): print(d["id"])' "$PROJECT" |
    while read -r id; do api -X DELETE "https://api.tailscale.com/api/v2/device/$id" >/dev/null && echo "deleted device $id"; done
}

case "${1:-}" in
up) up ;;
collector) collector ;;
compose)
  shift
  stack_env
  compose "$@"
  ;;
down) down ;;
*) echo "usage: $0 up|collector|compose <args>|down" >&2; exit 2 ;;
esac
