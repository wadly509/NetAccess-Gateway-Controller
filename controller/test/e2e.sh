#!/usr/bin/env bash
# End-to-end test of the controller (docs/controller-konsepsyon.md, section
# 7): Postgres, the controller and a gateway, each in a Docker container on
# their own network. The gateway's container runs the network of
# gateway/test/netns.sh, so it reaches the controller through the NAT of its
# upstream router, and the controller has no route to it. The script runs on
# the host and drives the containers with docker exec, so it sticks to bash
# 3.2 (macOS); it reads JSON with jq.
set -euo pipefail
cd "$(dirname "$0")/.."

run=netaccess-e2e-$$
net=$run
pg=$run-postgres
ctrl=$run-controller
gw=$run-gateway
# Fixed addresses: test/controller.json names the controller's.
subnet=10.231.77
ctrl_ip=$subnet.10

pass() { echo "PASS: $*"; }
fail() {
  echo "FAIL: $*" >&2
  echo "--- controller log" >&2
  docker logs "$ctrl" 2>&1 | tail -20 >&2 || true
  if docker exec "$gw" true 2>/dev/null; then
    echo "--- gateway log" >&2
    docker exec "$gw" tail -20 /tmp/gateway.log >&2 || true
  fi
  exit 1
}
cleanup() {
  docker rm -f "$gw" "$ctrl" "$pg" >/dev/null 2>&1 || true
  docker network rm "$net" >/dev/null 2>&1 || true
}
trap cleanup EXIT

sql() { docker exec "$pg" psql -U postgres -d netaccess -Atc "$1"; }

# request METHOD PATH [curl args...] calls the API from inside the controller
# container and sets $status, $body and $headers.
request() {
  local method=$1 path=$2 out
  shift 2
  out=$(docker exec "$ctrl" curl -sk -D /tmp/headers -X "$method" -w '\n%{http_code}' "$@" "https://localhost$path") ||
    fail "curl $method $path"
  status=$(printf '%s' "$out" | tail -n 1)
  body=$(printf '%s' "$out" | sed '$d')
  headers=$(docker exec "$ctrl" cat /tmp/headers | tr -d '\r')
}

wait_healthy() {
  local code=
  for _ in $(seq 60); do
    code=$(docker exec "$ctrl" curl -sk -o /dev/null -w '%{http_code}' https://localhost/healthz 2>/dev/null || true)
    [[ $code == 200 ]] && return 0
    sleep 0.5
  done
  fail "/healthz did not answer 200 (last answer: '$code')"
}

# served_pin computes the pin of the certificate the controller serves.
served_pin() {
  docker exec "$ctrl" sh -c 'openssl s_client -connect localhost:443 </dev/null 2>/dev/null |
    openssl x509 -pubkey -noout | openssl pkey -pubin -outform der |
    openssl dgst -sha256 -binary | base32 -w0' | tr -d '=' | sed -E 's/(....)/\1-/g; s/-$//'
}

docker network create --subnet "$subnet.0/24" "$net" >/dev/null ||
  fail "could not create the Docker network $subnet.0/24; is another network using it?"
docker run -d --name "$pg" --network "$net" --ip "$subnet.5" --network-alias postgres \
  -e POSTGRES_PASSWORD=test -e POSTGRES_DB=netaccess postgres:17-alpine >/dev/null
# During its first setup Postgres listens on a socket only, so wait for TCP.
for _ in $(seq 60); do
  docker exec "$pg" pg_isready -q -h 127.0.0.1 -U postgres && break
  sleep 0.5
done
docker exec "$pg" pg_isready -q -h 127.0.0.1 -U postgres || fail "Postgres did not start"

docker run -d --name "$ctrl" --network "$net" --ip "$ctrl_ip" netaccess-controller-e2e >/dev/null
wait_healthy

want_tables="audit_log gateways organizations plans sessions sites ticket_batches tickets usage user_sessions users"
tables=$(sql "SELECT string_agg(table_name, ' ' ORDER BY table_name COLLATE \"C\") FROM information_schema.tables
  WHERE table_schema = 'public' AND table_name <> 'schema_migrations'")
[[ $tables == "$want_tables" ]] || fail "tables after the migrations: '$tables', want '$want_tables'"
files=$(ls internal/store/migrations/*.sql | wc -l | tr -d ' ')
applied=$(sql "SELECT count(*) FROM schema_migrations")
[[ $applied == "$files" ]] || fail "$applied migrations recorded, want $files"
[[ $(docker logs "$ctrl" 2>&1) == *"store: $files migrations applied"* ]] || fail "the log does not say $files migrations were applied"
pass "migrations on an empty database: $applied applied, tables $tables"

pass "/healthz answers 200"

pin=$(docker exec "$ctrl" netaccess-controller pin)
re='^([A-Z2-7]{4}-){12}[A-Z2-7]{4}$'
[[ $pin =~ $re ]] || fail "pin '$pin' is not 13 groups of 4 base32 characters"
served=$(served_pin)
[[ $served == "$pin" ]] || fail "the served certificate has pin $served, the pin command says $pin"
mode=$(docker exec "$ctrl" stat -c %a /var/lib/netaccess-controller/tls.key)
[[ $mode == 600 ]] || fail "tls.key has mode $mode, want 600"
pass "pin $pin is the served certificate's, and tls.key has mode 600"

out=$(printf 'correct horse battery\n' |
  docker exec -i "$ctrl" netaccess-controller admin create -org "WiFi Test" -email Admin@Example.com 2>&1) ||
  fail "admin create: $out"
out=$(printf 'another password\n' |
  docker exec -i "$ctrl" netaccess-controller admin create -org "Other" -email other@example.com 2>&1) &&
  fail "a second organization was created: $out"
[[ $out == *"an organization already exists"* ]] || fail "second admin create: $out"
pass "admin create made the organization and its owner, and refuses a second organization"

request POST /v1/login -H 'Content-Type: application/json' \
  -d '{"email": "admin@example.com", "password": "correct horse battery"}'
[[ $status == 200 ]] || fail "login with the right password: $status $body"
cookie_line=$(printf '%s\n' "$headers" | grep -i '^set-cookie: netaccess_session=') || fail "login set no session cookie"
for attr in HttpOnly Secure SameSite=Lax; do
  [[ $cookie_line == *"$attr"* ]] || fail "the session cookie lacks $attr: $cookie_line"
done
cookie=$(printf '%s' "$cookie_line" | sed -E 's/^[^:]*: *([^;]*).*/\1/')
request GET /v1/me -H "Cookie: $cookie"
[[ $status == 200 && $body == *'"email":"admin@example.com"'* ]] || fail "/v1/me with the cookie: $status $body"
logins=$(sql "SELECT count(*) FROM audit_log WHERE action = 'user.login'")
[[ $logins == 1 ]] || fail "$logins user.login entries in audit_log, want 1"
pass "login with the right password: 200, cookie HttpOnly, Secure and SameSite=Lax, /v1/me works, user.login in audit_log"

request POST /v1/login -H 'Content-Type: application/json' \
  -d '{"email": "admin@example.com", "password": "wrong password"}'
[[ $status == 401 ]] || fail "login with a wrong password: $status $body"
request GET /v1/me
[[ $status == 401 ]] || fail "/v1/me without a cookie: $status $body"
pass "login with a wrong password: 401"

before=$(sql "SELECT version || ' ' || applied_at FROM schema_migrations ORDER BY version")
docker restart "$ctrl" >/dev/null
wait_healthy
after=$(sql "SELECT version || ' ' || applied_at FROM schema_migrations ORDER BY version")
[[ $after == "$before" ]] || fail "schema_migrations changed across the restart: '$before' -> '$after'"
# Not "docker logs | grep -q": with pipefail, docker logs may die of SIGPIPE
# once grep has its line, and the check fails.
[[ $(docker logs "$ctrl" 2>&1) == *"store: 0 migrations applied"* ]] || fail "after the restart the log does not say 0 migrations were applied"
pass "after a restart no migration ran again, and /healthz answers 200"

pin2=$(docker exec "$ctrl" netaccess-controller pin)
served=$(served_pin)
[[ $pin2 == "$pin" && $served == "$pin" ]] || fail "the pin changed across the restart: $pin -> $pin2 (served: $served)"
request GET /v1/me -H "Cookie: $cookie"
[[ $status == 200 ]] || fail "the session stopped working after the restart: $status $body"
pass "after a restart the pin is the same ($pin), and the session still works"

# ---- Stage 1: adoption, TLS, connection, heartbeat, revocation
# ---- Stage 2: tickets (and a 401, which does not revoke)
# ---- Stage 3: session reports, outbox, retention
# ---- Stage 4: usage mode (Pause, Continue, automatic pause)
# ---- Stage 5: config (config.push)

gw() { docker exec "$gw" "$@"; }
client() { docker exec "$gw" ip netns exec client "$@"; }
upstream() { docker exec "$gw" ip netns exec upstream "$@"; }
gwdb() { docker exec "$gw" sqlite3 /var/lib/netaccess/gateway.db "$1"; }

# api METHOD PATH [JSON] calls the API as the admin logged in above.
api() {
  if [[ $# -gt 2 ]]; then
    request "$1" "$2" -H "Cookie: $cookie" -H 'Content-Type: application/json' -d "$3"
  else
    request "$1" "$2" -H "Cookie: $cookie"
  fi
}
field() { printf '%s' "$body" | jq -r "$1"; }
audited() { sql "SELECT count(*) FROM audit_log WHERE action = '$1' AND target = '$2'"; }

# start_gateway [VAR=value...] starts the gateway with the given environment,
# in its own process group, so that stop_gateway also stops its dnsmasq, like
# systemd does.
start_gateway() {
  docker exec -d "$gw" env "$@" setsid sh -c 'echo $$ >/tmp/gateway.pid; exec netaccess-gateway run >>/tmp/gateway.log 2>&1'
}
stop_gateway() {
  gw sh -c 'pid=$(cat /tmp/gateway.pid); kill $pid; while kill -0 $pid 2>/dev/null; do sleep 0.1; done
    kill -- -$pid 2>/dev/null; sleep 0.5'
}
# mark_gateway_log remembers the end of the gateway's log; gateway_log_since
# prints what came after.
mark_gateway_log() { gw_mark=$(gw sh -c 'wc -l </tmp/gateway.log' | tr -d ' '); }
gateway_log_since() { gw tail -n "+$((gw_mark + 1))" /tmp/gateway.log; }
# wait_gateway_log TEXT waits up to 30 s for TEXT in the gateway's log since the mark.
wait_gateway_log() {
  for _ in $(seq 30); do
    [[ $(gateway_log_since) == *"$1"* ]] && return 0
    sleep 1
  done
  return 1
}
adoptions() { docker logs "$ctrl" 2>&1 | grep -c 'api: adopt from' || true; }

# wait_until SECONDS COMMAND... runs COMMAND every second until it succeeds,
# for up to SECONDS, and sets $waited to the seconds it took.
wait_until() {
  local limit=$1 start
  shift
  start=$(date +%s)
  until "$@"; do
    (( $(date +%s) - start >= limit )) && return 1
    sleep 1
  done
  waited=$(($(date +%s) - start))
}
# wait_gateway ID CONDITION SECONDS waits until the jq CONDITION holds for
# the gateway in the API, and sets $waited to the seconds it took.
gateway_is() { api GET "/v1/gateways/$1"; [[ $(field "$2") == true ]]; }
wait_gateway() { wait_until "$3" gateway_is "$1" "$2"; }
has_ticket() { [[ $(gwdb "SELECT count(*) FROM tickets WHERE code = '$1'") == 1 ]]; }
# sessions_are CODE COUNT: the API shows COUNT sessions of the ticket CODE.
sessions_are() { api GET "/v1/tickets/$1/sessions"; [[ $status == 200 && $(field length) == "$2" ]]; }
ticket_id() { sql "SELECT id FROM tickets WHERE code = '$1'"; }
last_event_seq() { sql "SELECT last_event_seq FROM gateways WHERE id = '$1'"; }
# download BYTES fetches BYTES from the internet, from the client.
download() { client curl -s -o /dev/null -m 60 "https://speed.cloudflare.com/__down?bytes=$1"; }
session_ended() { [[ $(gwdb "SELECT count(*) FROM sessions WHERE ticket_code = '$1' AND ended_at IS NOT NULL") == 1 ]]; }
session_active() { [[ $(gwdb "SELECT count(*) FROM sessions WHERE ticket_code = '$1' AND ended_at IS NULL") == 1 ]]; }
# last_session CODE COLUMNS prints columns of the ticket's last session on the gateway.
last_session() { gwdb "SELECT $2 FROM sessions WHERE ticket_code = '$1' ORDER BY id DESC LIMIT 1"; }
seconds_used() { gwdb "SELECT seconds_used FROM tickets WHERE code = '$1'"; }
controller_seconds_are() { api GET "/v1/tickets/$1"; [[ $(field .seconds_used) == "$2" ]]; }
client2() { docker exec "$gw" ip netns exec client2 "$@"; }
# portal DEVICE [curl args...] URL calls the portal from the client (1, at
# $client_ip) or the second device of stage 4 (2), and prints the answer.
portal() {
  local device=$1
  shift
  if [[ $device == 1 ]]; then client curl -s --interface "$client_ip" -H 'Origin: http://10.10.0.1' "$@"; else client2 curl -s -H 'Origin: http://10.10.0.1' "$@"; fi
}
portal_login() { portal "$1" -o /dev/null -w '%{http_code}' -d "code=$2" http://10.10.0.1/login; }
# config_applied REV: the gateway applied its site's config of rev REV, the
# controller has its config.ack ok, and the gateway's database has it.
config_applied() {
  api GET "/v1/gateways/$g3"
  [[ $(field ".config_rev == $1 and .site_config_rev == $1 and .config_error == null") == true &&
     $(gwdb "SELECT rev FROM config") == "$1" ]]
}
# site_patch JSON changes the site, and sets $rev to its new config_rev.
site_patch() {
  api PATCH "/v1/sites/$site" "$1"
  [[ $status == 200 ]] || fail "stage 5: PATCH site $1: $status $body"
  rev=$(field .config_rev)
}
# outside_reach: from an address of the client that is not logged in, like a
# device that is not, example.com resolves to its real address, kept in
# $example_ip, and HTTPS to it works. The query must leave from that address
# too: curl --interface does not move the system resolver's.
outside_reach() {
  example_ip=$(client dig +short -b 10.10.0.51 @10.10.0.1 example.com A | awk '/^[0-9.]+$/ {print; exit}')
  [[ -n $example_ip && $example_ip != 10.10.0.1 ]] &&
    client curl -s -m 5 -o /dev/null --interface 10.10.0.51 --resolve "example.com:443:$example_ip" https://example.com
}
tethering_blocked() { [[ $(gw nft list chain inet netaccess from_client) == *"ip ttl"* ]]; }
# shared_ping: a ping from the logged-in client that left with TTL 63, as
# from a device behind a phone's hotspot, gets an answer.
shared_ping() { client ping -q -c 2 -W 2 -t 63 -I "$client_ip" 1.1.1.1 >/dev/null 2>&1; }
# usage_plan NAME MINUTES IDLE_PAUSE_MINUTES creates a plan in usage mode, and sets $plan_id.
usage_plan() {
  api POST /v1/plans "{\"name\": \"$1\", \"minutes\": $2, \"time_mode\": \"usage\", \"idle_pause_minutes\": $3, \"idle_threshold_kb_per_min\": 20}"
  [[ $status == 201 ]] || fail "stage 4: create plan $1: $status $body"
  plan_id=$(field .id)
}

# add_gateway NAME [SITE] adds a gateway to the site, and sets $gid, $code and $command.
add_gateway() {
  api POST "/v1/sites/${2:-$site}/gateways" "{\"name\": \"$1\"}"
  [[ $status == 201 ]] || fail "add gateway $1: $status $body"
  gid=$(field .id)
  code=$(field .adoption_code)
  command=$(field .adopt_command)
}
# create_batch SITE PLAN COUNT [VALID_UNTIL] creates tickets, and sets $codes
# to their codes, by rev.
create_batch() {
  local valid=
  [[ -n ${4:-} ]] && valid=", \"valid_until\": \"$4\""
  api POST "/v1/sites/$1/ticket-batches" "{\"plan_id\": \"$2\", \"count\": $3$valid}"
  [[ $status == 201 ]] || fail "create a batch of $3 tickets: $status $body"
  codes=($(field '.codes[]'))
  [[ ${#codes[@]} == "$3" ]] || fail "batch of $3 tickets has ${#codes[@]} codes"
}

# login_page IP CODE logs in from the client's address IP, and prints the page.
# The portal refuses a POST whose Origin is not its own (curl sends none).
login_page() { client curl -s -L --interface "$1" -H 'Origin: http://10.10.0.1' -d "code=$2" http://10.10.0.1/login; }
login_status() { client curl -s -o /dev/null -w '%{http_code}' --interface "$1" -H 'Origin: http://10.10.0.1' -d "code=$2" http://10.10.0.1/login; }
logged_in() { client curl -s --interface "$1" http://10.10.0.1/ | grep -q "Ou konekte"; }

# --init reaps the processes start_gateway detaches, so stop_gateway sees them end.
docker run -d --init --name "$gw" --privileged --network "$net" --ip "$subnet.20" netaccess-gateway-e2e sleep infinity >/dev/null
gw bash /netns.sh || fail "network of the gateway's container"
start_gateway
client dhcpcd -4 -1 -t 20 eth0 >/dev/null 2>&1 || fail "the client got no DHCP lease"
client_ip=$(client ip -4 -o addr show eth0 | awk '{print $4}' | cut -d/ -f1)
# More addresses on the client, which never log in, so they see the error
# pages. They share the client's MAC: a login from one of them would end the
# client's session ("replaced").
for a in 51 53; do client ip addr add "10.10.0.$a/24" dev eth0; done
gw curl -sk -m 5 -o /dev/null "https://$ctrl_ip/healthz" || fail "the gateway cannot reach the controller"
pass "the gateway runs behind the NAT of its upstream router, reaches the controller and is not adopted; the client has $client_ip"

# Before its adoption the gateway works on its own, with local tickets.
local_codes=($(gw netaccess-gateway tickets create -n 3 -minutes 30))
[[ $(login_status "$client_ip" "${local_codes[0]}") == 303 ]] || fail "login with a local ticket before the adoption"

api POST /v1/sites '{"name": "WiFi Test"}'
[[ $status == 201 ]] || fail "create site: $status $body"
site=$(field .id)
add_gateway "Gateway 1"
code1=$code
[[ $code1 =~ ^[2-9A-HJ-NP-Z]{4}-[2-9A-HJ-NP-Z]{4}$ ]] || fail "adoption code '$code1'"
[[ $(field .pin) == "$pin" && $(field .status) == pending ]] || fail "added gateway: $body"
[[ $command == "sudo netaccess-gateway adopt -controller https://$ctrl_ip -code $code1 -pin $pin" ]] ||
  fail "adopt command '$command'"
audits=$(sql "SELECT string_agg(action, ' ' ORDER BY id) FROM audit_log WHERE action <> 'user.login'")
[[ $audits == "site.create gateway.add" ]] || fail "audit_log has '$audits'"
pass "the API made a site and a gateway, with code $code1, the pin and the adopt command; audit_log has $audits"

wrong=AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA
out=$(gw netaccess-gateway adopt -controller "https://$ctrl_ip" -code "$code1" -pin "$wrong" 2>&1) &&
  fail "adopt with a wrong pin worked: $out"
[[ $out == *"pin mismatch: the controller's key has pin $pin"* ]] || fail "adopt with a wrong pin: $out"
[[ $(adoptions) == 0 ]] || fail "the controller received the code despite the wrong pin"
pass "(2) with a wrong pin, adopt stops before sending the code"

out=$(printf 'no\n' | docker exec -i "$gw" netaccess-gateway adopt -controller "https://$ctrl_ip" -code "$code1" 2>&1) &&
  fail "adopt went on after 'no': $out"
[[ $out == *"$pin"* && $out == *"adoption cancelled"* ]] || fail "adopt without a pin, answer no: $out"
[[ $(adoptions) == 0 ]] || fail "the controller received the code after 'no'"
out=$(printf 'yes\n' | docker exec -i "$gw" netaccess-gateway adopt -controller "https://$ctrl_ip" -code "$code1" 2>&1) ||
  fail "adopt without a pin, answer yes: $out"
[[ $out == *"$pin"* && $out == *Adopted* ]] || fail "adopt without a pin, answer yes: $out"
stored=$(gwdb "SELECT gateway_id || ' ' || pin FROM controller")
[[ $stored == "$gid $pin" ]] || fail "the gateway stored '$stored', want '$gid $pin'"
pass "(3) TOFU: adopt without -pin shows the API's pin; after 'no' the controller received nothing, after 'yes' the gateway adopted and kept the pin; (2) so the code was still valid"

[[ $out == *"Deleted the 3 tickets the gateway had"* ]] || fail "stage 2 (7): adopt did not say it deleted the 3 local tickets: $out"
[[ $(gwdb "SELECT count(*) FROM tickets") == 0 && $(gwdb "SELECT count(*) FROM sessions") == 0 ]] ||
  fail "stage 2 (7): tickets or sessions left after the adoption"
out=$(gw netaccess-gateway tickets create 2>&1) && fail "stage 2 (7): tickets create worked on an adopted gateway: $out"
[[ $out == *"adopted by a controller"* ]] || fail "stage 2 (7): tickets create: $out"
pass "stage 2 (7): adopt deleted the 3 local tickets and their session, and tickets create is refused"

out=$(gw netaccess-gateway adopt -controller "https://$ctrl_ip" -code "$code1" -pin "$pin" 2>&1) &&
  fail "the same code adopted twice: $out"
[[ $out == *"unknown, used or expired adoption code"* ]] || fail "code used twice: $out"
add_gateway "Gateway 2"
sql "UPDATE gateways SET adoption_expires_at = now() - interval '1 minute' WHERE id = '$gid'" >/dev/null
out=$(gw netaccess-gateway adopt -controller "https://$ctrl_ip" -code "$code" -pin "$pin" 2>&1) &&
  fail "an expired code adopted: $out"
[[ $out == *"unknown, used or expired adoption code"* ]] || fail "expired code: $out"
for i in 1 2 3 4 5; do
  request POST /v1/adopt -H 'Content-Type: application/json' -d '{"code": "WRONG234"}'
  [[ $status == 403 ]] || fail "unknown code $i: $status $body"
done
request POST /v1/adopt -H 'Content-Type: application/json' -d '{"code": "WRONG234"}'
[[ $status == 429 ]] || fail "6th unknown code within a minute: $status $body"
pass "(6) the controller refuses a code used twice, an expired code, and the 6th unknown code within a minute (429)"

add_gateway "Gateway 3"
g3=$gid
out=$(gw sh -c "${command#sudo }" 2>&1) || fail "the adopt command from the API: $out"
mark_gateway_log
stop_gateway
start_gateway
wait_gateway "$g3" .online 5 || fail "(1) the gateway is not online 5 s after it restarted"
online_after=$waited
wait_gateway_log "connected to wss://$ctrl_ip/v1/gateway/ws as gateway $g3" || fail "(1) the gateway's log does not show the connection"
wait_gateway "$g3" '.last_heartbeat != null' 5 || fail "(1) no heartbeat stored: $body"
[[ $(field .status) == active && $(field .version) == 0.2.0 && $(field .hostname) == "$(gw hostname)" ]] ||
  fail "(1) gateway after adoption: $body"
[[ $(field .wan_mac) == "$(gw cat /sys/class/net/wan0/address)" ]] || fail "(1) wan_mac in $body"
skew=$(field .clock_skew_ms)
(( skew > -5000 && skew < 5000 )) || fail "(1) clock_skew_ms $skew"
[[ $(field .last_heartbeat.active_sessions) == 0 && $(field .last_heartbeat.mem_free_mb) -gt 0 ]] ||
  fail "(1) no heartbeat stored: $body"
pass "(1) with the API's command (adopt -pin), the gateway is online ${online_after} s after its restart, without any test CA; the controller has its version, hostname, WAN MAC, clock skew (${skew} ms) and heartbeat"

docker restart "$ctrl" >/dev/null
restarted=$(date +%s)
wait_healthy
wait_gateway "$g3" .online 70 || fail "(7) the gateway is not online 70 s after the controller restarted"
pass "(7) after the controller restarted, the gateway is online again within $(($(date +%s) - restarted)) s"

# Stage 2 (1): a plan, and 10 tickets that reach the gateway at once.
api POST /v1/plans '{"name": "1 è", "minutes": 60, "down_kbps": 1000, "up_kbps": 500, "price_htg": 25}'
[[ $status == 201 && $(field .time_mode) == continuous && $(field .idle_pause_minutes) == 5 &&
   $(field .idle_threshold_kb_per_min) == 20 ]] || fail "stage 2 (1): create plan: $status $body"
plan=$(field .id)
create_batch "$site" "$plan" 10
ten=("${codes[@]}")
wait_until 10 has_ticket "${ten[9]}" || fail "stage 2 (1): the 10 tickets did not reach the gateway"
lower=$(printf '%s' "${ten[0]}" | tr 'A-Z' 'a-z')
[[ $(login_status "$client_ip" "$lower") == 303 ]] || fail "stage 2 (1): login with ${lower}"
logged_in "$client_ip" || fail "stage 2 (1): the portal does not show the session"
class=$(printf '1:%x' "${client_ip##*.}")
gw tc class show dev lan0 classid "$class" | grep -q "rate 1Mbit" || fail "stage 2 (1): download class: $(gw tc class show dev lan0)"
gw tc class show dev wan0 classid "$class" | grep -q "rate 500Kbit" || fail "stage 2 (1): upload class: $(gw tc class show dev wan0)"
batch_audits=$(sql "SELECT count(*) FROM audit_log WHERE action = 'ticket_batch.create'")
[[ $(audited plan.create "plan:$plan") == 1 && $batch_audits == 1 ]] || fail "stage 2 (1): audit_log lacks plan.create or ticket_batch.create"
pass "stage 2 (1): a plan and a batch of 10 tickets from the API; the gateway had them within ${waited} s, a client logged in with $lower (lower case) and got the plan's 1000/500 kbit/s; audit_log has plan.create and ticket_batch.create"

# Stage 3 (1): the session reaches the API at once, its data with the next
# usage.report (every 60 s, after a Tick every 10 s).
wait_until 5 sessions_are "${ten[0]}" 1 || fail "stage 3 (1): the session is not in the API 5 s after the login: $status $body"
appeared=$waited
download 1000000 || fail "stage 3 (1): the client's download of 1 MB"
data_reported() { api GET "/v1/tickets/${ten[0]}/sessions"; (( $(field '.[0].bytes_down') >= 1000000 && $(field '.[0].seconds') > 0 )); }
wait_until 70 data_reported || fail "stage 3 (1): the 1 MB is not in the API 70 s after the download: $body"
pass "stage 3 (1): the session was in the API within ${appeared} s of the login, its 1 MB and its seconds ($(field '.[0].seconds')) within ${waited} s of the download"

# Stage 2 (6) starts: a ticket valid for 30 s.
short_until=$(docker exec "$ctrl" date -u -d '+30 seconds' +%Y-%m-%dT%H:%M:%SZ)
short_created=$(date +%s)
create_batch "$site" "$plan" 1 "$short_until"
short=${codes[0]}
wait_until 10 has_ticket "$short" || fail "stage 2 (6): the 30-second ticket did not reach the gateway"

api PATCH "/v1/plans/$plan" '{"price_htg": 30}'
[[ $status == 200 && $(field .price_htg) == 30 ]] || fail "stage 2 (2): change the price: $status $body"
api GET "/v1/tickets/${ten[1]}"
[[ $status == 200 && $(field .price_htg) == 25 ]] || fail "stage 2 (2): ticket after the price change: $status $body"
[[ $(audited plan.update "plan:$plan") == 1 ]] || fail "stage 2 (2): no plan.update in audit_log"
pass "stage 2 (2): after the plan's price went from 25 to 30 HTG, its tickets keep 25 HTG"

mark_gateway_log
create_batch "$site" "$plan" 5000
want_rev=5011
wait_gateway "$g3" ".tickets_rev == $want_rev and .site_tickets_rev == $want_rev" 60 ||
  fail "stage 2 (3): the gateway's tickets_rev is not $want_rev 60 s after the batch: $body"
[[ $(gwdb "SELECT tickets_rev FROM controller") == "$want_rev" && $(gwdb "SELECT count(*) FROM tickets") == 5011 ]] ||
  fail "stage 2 (3): the gateway's database has tickets_rev $(gwdb "SELECT tickets_rev FROM controller") and $(gwdb "SELECT count(*) FROM tickets") tickets"
pages=$(gateway_log_since | grep -c "controller: 1000 tickets stored" || true)
[[ $pages == 5 ]] || fail "stage 2 (3): $pages pages of 1000 tickets, want 5"
pass "stage 2 (3): 5000 tickets reached the gateway in 5 pages of 1000 within ${waited} s; its tickets_rev is the site's ($want_rev)"

wait_for=$(( short_created + 40 - $(date +%s) ))
(( wait_for > 0 )) && sleep "$wait_for"
login_page 10.10.0.51 "$short" | grep -q "Tikè sa a pa valid ankò." || fail "stage 2 (6): the ticket past its valid_until was not refused"
pass "stage 2 (6): 40 s after a batch valid for 30 s, its ticket gets \"Tikè sa a pa valid ankò.\""

api POST "/v1/tickets/${ten[0]}/revoke"
[[ $status == 200 ]] || fail "stage 2 (5): revoke: $status $body"
revoked_session() { [[ $(gwdb "SELECT count(*) FROM sessions WHERE ticket_code = '${ten[0]}' AND end_reason = 'revoked'") == 1 ]]; }
wait_until 15 revoked_session || fail "stage 2 (5): the session did not end with 'revoked' within 15 s"
logged_in "$client_ip" && fail "stage 2 (5): the portal still shows the session"
login_page "$client_ip" "${ten[0]}" | grep -q "Tikè sa a anile." || fail "stage 2 (5): a new login with the revoked ticket"
[[ $(audited ticket.revoke "ticket:${ten[0]}") == 1 ]] || fail "stage 2 (5): no ticket.revoke in audit_log"
pass "stage 2 (5): after the API revoked the ticket in use, its session ended within ${waited} s (revoked), the client is back on the portal, a new login gets \"Tikè sa a anile.\", and audit_log has ticket.revoke"

# A fake controller at the same address: the same software with another key.
key_dir=/var/lib/netaccess-controller
docker exec "$ctrl" sh -c "cd $key_dir && mv tls.key tls.key.real && rm tls.crt"
mark_gateway_log
docker restart "$ctrl" >/dev/null
wait_healthy
fake=$(docker exec "$ctrl" netaccess-controller pin)
[[ $fake != "$pin" ]] || fail "(4) the fake controller has the real pin"
wait_gateway_log "pin mismatch: the controller's key has pin $fake, expected $pin" ||
  fail "(4) the gateway's log does not show the pin mismatch"
api GET "/v1/gateways/$g3"
[[ $(field .online) == false ]] || fail "(4) the gateway is online with the fake controller"
[[ $(login_status "$client_ip" "${ten[2]}") == 303 ]] || fail "(4) login while the controller has another key"
download 100000 || fail "(4) download while the controller has another key" # bytes for section 4.4
logged_in "$client_ip" || fail "(4) the portal does not show the session"
docker exec "$ctrl" sh -c "cd $key_dir && mv tls.key.real tls.key && rm tls.crt"
docker restart "$ctrl" >/dev/null
restarted=$(date +%s)
wait_healthy
[[ $(docker exec "$ctrl" netaccess-controller pin) == "$pin" ]] || fail "(4) the real key did not come back"
wait_gateway "$g3" .online 70 || fail "(4) the gateway is not online 70 s after the real key came back"
pass "(4) with another key at the controller's address, the gateway refuses to connect, logs the pin mismatch and stays offline while logins go on; with the real key it is online again within $(($(date +%s) - restarted)) s"

# Stage 3 (2): tickets of a minute, for complete sessions while blocked.
api POST /v1/plans '{"name": "1 min", "minutes": 1}'
[[ $status == 201 ]] || fail "stage 3 (2): create plan: $status $body"
create_batch "$site" "$(field .id)" 3
mins=("${codes[@]}")
wait_until 10 has_ticket "${mins[2]}" || fail "stage 3 (2): the tickets of a minute did not reach the gateway"

upstream nft add table ip e2e_block
upstream nft add chain ip e2e_block forward '{ type filter hook forward priority 0; }'
upstream nft add rule ip e2e_block forward ip daddr "$ctrl_ip" drop
upstream nft add rule ip e2e_block forward ip saddr "$ctrl_ip" drop
blocked=$(date +%s)
for i in 0 1 2; do
  [[ $(login_status "$client_ip" "${mins[$i]}") == 303 ]] || fail "stage 3 (2): login with ${mins[$i]} while the controller is blocked"
  download 100000 || fail "stage 3 (2): download during session $((i + 1))"
  wait_until 90 session_ended "${mins[$i]}" || fail "stage 3 (2): session $((i + 1)) did not end 90 s after its login"
  if [[ $i == 0 ]]; then
    left=$((100 - ($(date +%s) - blocked)))
    wait_gateway "$g3" '.online | not' "$left" || fail "(8) the gateway is still online 100 s after upstream blocked the controller"
    offline_after=$(($(date +%s) - blocked))
  fi
done
[[ $(gwdb "SELECT count(*) FROM sessions WHERE ticket_code IN ('${mins[0]}', '${mins[1]}', '${mins[2]}') AND end_reason = 'expired'") == 3 ]] ||
  fail "stage 3 (2): the 3 sessions did not end with expired"

# Stage 3 (4): the outbox outlives a restart while offline. The gateway also
# gets 10000 more events, 5000 sessions of 1000 bytes on ${ten[9]}, so the
# controller is still busy with them in stage 3 (3).
synthetic="WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 5000),
    e(k, event) AS (VALUES (0, 'start'), (1, 'end'))
  INSERT INTO outbox (type, data, created_at)
  SELECT 'session.report', json_object('seq', 0, 'event', event, 'session', json_object(
      'id', printf('00000000-0000-4000-8000-%012d', i), 'ticket_code', '${ten[9]}',
      'mac', '02:00:00:00:00:99', 'ip', '10.10.0.199',
      'started_at', strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-2 hours'),
      'ended_at', CASE k WHEN 1 THEN strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-2 hours', '+1 second') END,
      'end_reason', CASE k WHEN 1 THEN 'replaced' ELSE '' END,
      'seconds', k, 'bytes_up', 0, 'bytes_down', k * 1000)), unixepoch()
  FROM n, e ORDER BY i, k"
outbox_before=$(gwdb "SELECT count(*) FROM outbox")
(( outbox_before >= 6 )) || fail "stage 3 (4): the outbox has $outbox_before events, want at least the 3 sessions' 6"
stop_gateway
gwdb "$synthetic"
start_gateway
outbox_after=$(gwdb "SELECT count(*) FROM outbox")
[[ $outbox_after == $((outbox_before + 10000)) ]] || fail "stage 3 (4): the outbox has $outbox_after events after the restart, want $((outbox_before + 10000))"
pass "stage 3 (4): the gateway restarted while offline, and its outbox is still there ($outbox_before events, and the 10000 added)"

[[ $(login_status "$client_ip" "${ten[3]}") == 303 ]] || fail "(8) login while the controller is blocked"
create_batch "$site" "$plan" 1
late=${codes[0]}
login_page 10.10.0.51 "$late" | grep -q "Kòd sa a pa bon." || fail "stage 2 (4): a ticket made while the controller is blocked works already"

# Stage 3 (3): kill -9 the controller while it stores the outbox.
start_seq=$(last_event_seq "$g3")
end_seq=$(gwdb "SELECT max(seq) FROM outbox")
upstream nft delete table ip e2e_block
unblocked=$(date +%s)
killed=
while (( $(date +%s) - unblocked < 150 )); do
  stored=$(last_event_seq "$g3")
  if (( stored > start_seq + 500 && stored < end_seq - 500 )); then
    docker kill -s KILL "$ctrl" >/dev/null
    killed=$stored
    break
  fi
  (( stored >= end_seq - 500 )) && break
  sleep 0.2
done
[[ -n $killed ]] || fail "stage 3 (3): the controller was not caught storing the outbox (events $start_seq to $end_seq, stored up to $stored)"
docker start "$ctrl" >/dev/null
wait_healthy
wait_gateway "$g3" .online 100 || fail "(8) the gateway is not online 100 s after upstream unblocked the controller"
online_after=$(($(date +%s) - unblocked))
wait_until 10 has_ticket "$late" || fail "stage 2 (4): the ticket made while blocked is not on the gateway 10 s after it reconnected"
[[ $(login_status "$client_ip" "$late") == 303 ]] || fail "stage 2 (4): login with the ticket made while blocked"
pass "(8) blocked by upstream, the gateway is offline after ${offline_after} s and logins go on; unblocked (and the controller killed and restarted), it is online again after ${online_after} s"
pass "stage 2 (4): a ticket the API made while the controller was blocked works ${waited} s after the gateway reconnected"

drained() { [[ $(gwdb "SELECT count(*) FROM outbox") == 0 && $(last_event_seq "$g3") -ge $end_seq ]]; }
wait_until 120 drained || fail "stage 3 (3): the outbox is not empty 120 s after the restart: $(gwdb "SELECT count(*) FROM outbox") events left, last stored $(last_event_seq "$g3") of $end_seq"
t9=$(ticket_id "${ten[9]}")
[[ $(sql "SELECT count(*) FROM sessions WHERE ticket_id = '$t9'") == 5000 ]] || fail "stage 3 (3): $(sql "SELECT count(*) FROM sessions WHERE ticket_id = '$t9'") sessions of ${ten[9]}, want 5000"
api GET "/v1/tickets/${ten[9]}"
[[ $(field .bytes_used) == 5000000 && $(field .seconds_used) == 5000 ]] || fail "stage 3 (3): ${ten[9]} has $(field .bytes_used) bytes and $(field .seconds_used) seconds, want 5000000 and 5000"
off=$(sql "SELECT count(*) FROM tickets t WHERE t.site_id = '$site' AND (t.bytes_used, t.seconds_used) <>
  (SELECT coalesce(sum(bytes_up + bytes_down), 0), coalesce(sum(seconds), 0) FROM sessions WHERE ticket_id = t.id)")
[[ $off == 0 ]] || fail "stage 3 (3): $off tickets whose bytes_used or seconds_used is not the sum of their sessions"
[[ $(sql "SELECT (SELECT sum(bytes_up + bytes_down) FROM usage WHERE gateway_id = '$g3') =
  (SELECT sum(bytes_up + bytes_down) FROM sessions WHERE gateway_id = '$g3')") == t ]] || fail "stage 3 (3): the gateway's usage is not the sum of its sessions"
pass "stage 3 (3): killed with kill -9 after storing events up to $killed (of $start_seq to $end_seq), the controller got the rest after its restart: the 5000 sessions of ${ten[9]}, 5000000 bytes and 5000 seconds, and every ticket's and the gateway's usage is the sum of their sessions: nothing lost, nothing twice"

for i in 0 1 2; do
  sessions_are "${mins[$i]}" 1 || fail "stage 3 (2): the API shows $(field length) sessions of ${mins[$i]}, want 1"
  got=$(field '.[0] | "\(.id) \(.seconds) \(.bytes_up) \(.bytes_down) \(.end_reason)"')
  want=$(gwdb "SELECT uid || ' ' || seconds || ' ' || bytes_up || ' ' || bytes_down || ' ' || end_reason FROM sessions WHERE ticket_code = '${mins[$i]}'")
  [[ $got == "$want" ]] || fail "stage 3 (2): session of ${mins[$i]} in the API '$got', on the gateway '$want'"
  (( $(field '.[0].bytes_down') > 100000 )) || fail "stage 3 (2): session of ${mins[$i]} has $(field '.[0].bytes_down') bytes down, want the 100 kB download"
done
pass "stage 3 (2): the 3 sessions the client completed while the controller was blocked are in the API, one each, with the gateway's ID, seconds, data and end reason"

# Stage 3 (5): retention. Sessions of a finished ticket ended 91 and 89
# days ago, and one of a ticket still valid ended 91 days ago.
sql "UPDATE sessions SET ended_at = now() - interval '91 days' WHERE ticket_id = '$(ticket_id "${mins[0]}")';
  UPDATE sessions SET ended_at = now() - interval '89 days' WHERE ticket_id = '$(ticket_id "${mins[1]}")';
  UPDATE sessions SET ended_at = now() - interval '91 days' WHERE ticket_id = '$(ticket_id "${ten[2]}")'" >/dev/null
docker restart "$ctrl" >/dev/null
wait_healthy
retention_ran() { [[ $(docker logs "$ctrl" 2>&1) == *"store: deleted 1 sessions ended more than 90 days ago"* ]]; }
wait_until 10 retention_ran || fail "stage 3 (5): the controller's log does not say it deleted 1 session"
sessions_are "${mins[0]}" 0 || fail "stage 3 (5): the session of a finished ticket, ended 91 days ago, is still there"
sessions_are "${mins[1]}" 1 || fail "stage 3 (5): the session of a finished ticket, ended 89 days ago, is gone"
sessions_are "${ten[2]}" 1 || fail "stage 3 (5): the session of a ticket still valid, ended 91 days ago, is gone"
pass "stage 3 (5): after a restart the controller deleted the session of a finished ticket ended 91 days ago, and kept the one ended 89 days ago and the one of a ticket still valid"
wait_gateway "$g3" .online 70 || fail "the gateway is not online 70 s after the controller restarted"

# Stage 4: usage mode (section 4.6). A second device, with its own MAC, runs
# the tests that wait side by side with the client's.
gw ip netns add client2
client ip link add dev2 link eth0 type macvlan mode bridge
client ip link set dev2 netns client2
client2 ip link set lo up
client2 ip addr add 10.10.0.60/24 dev dev2
client2 ip link set dev2 up
client2 ip route add default via 10.10.0.1
usage_plan "10 min itilizasyon" 10 5
create_batch "$site" "$plan_id" 2
u1=${codes[0]} u2=${codes[1]}
create_batch "$site" "$plan_id" 1 "$(docker exec "$ctrl" date -u -d '+45 seconds' +%Y-%m-%dT%H:%M:%SZ)"
uv=${codes[0]}
usage_plan "Kanpe otomatik" 60 1
create_batch "$site" "$plan_id" 3
i1=${codes[0]} i2=${codes[1]} i3=${codes[2]}
usage_plan "San kanpe otomatik" 60 0
create_batch "$site" "$plan_id" 1
z0=${codes[0]}
usage_plan "1 min itilizasyon" 1 5
create_batch "$site" "$plan_id" 1
m1=${codes[0]}
wait_until 10 has_ticket "$m1" || fail "stage 4: the tickets in usage mode did not reach the gateway"
# The second device uses a ticket valid for 45 s more.
[[ $(portal_login 2 "$uv") == 303 ]] || fail "stage 4: login with $uv on the second device"

# Stage 4 (1): Pause after 30 s of traffic.
[[ $(portal_login 1 "$u1") == 303 ]] || fail "stage 4 (1): login with $u1"
[[ $(portal 1 http://10.10.0.1/) == *'action="/pause"'* ]] || fail "stage 4 (1): the page in usage mode has no Pause button"
client timeout 30 ping -q -i 0.5 1.1.1.1 >/dev/null || true
out=$(portal 1 -i -c /tmp/jar1 -X POST http://10.10.0.1/pause | tr -d '\r')
cookie_line=$(printf '%s\n' "$out" | grep -i '^set-cookie: code=') || fail "stage 4 (8): Pause set no cookie: $out"
for attr in "code=$u1" HttpOnly SameSite=Lax Expires=; do
  [[ $cookie_line == *"$attr"* ]] || fail "stage 4 (8): the cookie lacks $attr: $cookie_line"
done
[[ $out == *"Tan ki rete: <b>10 minit</b>. Antre kòd ou ankò pou w kontinye."* && $out == *'action="/continue"'* &&
   $out == *'action="/login"'* ]] || fail "stage 4 (1): the page after Pause lacks the time left, the Continue button or the code form: $out"
probe=$(client curl -s -o /dev/null -m 10 -w '%{http_code}' http://connectivitycheck.gstatic.com/generate_204 || true)
[[ $probe == 302 ]] || fail "stage 4 (1): after Pause the captive check gets $probe, want 302"
[[ $(last_session "$u1" end_reason) == paused ]] || fail "stage 4 (1): the session ended with '$(last_session "$u1" end_reason)', want paused"
used=$(seconds_used "$u1")
(( used >= 28 && used <= 32 )) || fail "stage 4 (1): the ticket used $used s, want 30 ± 2"
wait_until 5 controller_seconds_are "$u1" "$used" || fail "stage 4 (1): the controller has $(field .seconds_used) s used of $u1, want $used"
pass "stage 4 (1): after 30 s of traffic, Pause ended the session (paused), the captive check gets 302 again, and the ticket used $used s, on the gateway and on the controller"

# Stage 4 (2) and (8): a minute later, Continue with the cookie.
sleep 60
# Meanwhile the second device's ticket passed its valid_until: its session
# goes on, but once paused it cannot open another one (section 4.7).
[[ $(portal 2 http://10.10.0.1/) == *"Ou konekte"* ]] || fail "stage 4: the session of $uv ended at its valid_until"
out=$(portal 2 -i -X POST http://10.10.0.1/pause)
[[ $out == *"Tikè sa a pa valid ankò."* && $out != *"/continue"* && $out != *"Set-Cookie"* ]] ||
  fail "stage 4: Pause of $uv past its valid_until does not say it cannot go on, or still offers Continue: $out"
[[ $(portal 2 -d "code=$uv" http://10.10.0.1/login) == *"Tikè sa a pa valid ankò."* ]] ||
  fail "stage 4: login with $uv past its valid_until, after a pause, was not refused"
pass "stage 4: a session in usage mode goes on past its ticket's valid_until; once paused, the page says \"Tikè sa a pa valid ankò.\" without a Continue button, and so does a new login"
[[ $(portal 1 -o /dev/null -w '%{http_code}' -b /tmp/jar1 -X POST http://10.10.0.1/continue) == 303 ]] ||
  fail "stage 4 (8): Continue with the cookie did not log in"
page=$(portal 1 http://10.10.0.1/)
[[ $page == *"Ou konekte"* && $page == *"Tan ki rete: <b>10 minit</b>"* && $page == *'action="/pause"'* ]] ||
  fail "stage 4 (2): after a minute of pause, the page does not show 10 minutes left (9.5) and the Pause button: $page"
(( $(seconds_used "$u1") <= used + 2 )) || fail "stage 4 (2): the pause counted: $(seconds_used "$u1") s used"
portal 1 -X POST http://10.10.0.1/pause >/dev/null
out=$(portal 1 -X POST http://10.10.0.1/continue)
[[ $out == *'action="/login"'* && $out != *"Ou konekte"* ]] || fail "stage 4 (8): Continue without the cookie: $out"
[[ $(portal_login 1 "$u1") == 303 ]] || fail "stage 4 (8): login with the code after a Pause, without the cookie"
pass "stage 4 (2): after a minute of pause, Continue logged in again with 10 minutes left (9.5, not 8.5) and the Pause button"
pass "stage 4 (8): Pause keeps the code in a cookie (HttpOnly, SameSite=Lax, until valid_until); Continue logs in with it, without the code; without it, the code form works"

# Stage 4 (5): the time the gateway is off does not count.
[[ $(portal_login 1 "$u2") == 303 ]] || fail "stage 4 (5): login with $u2"
sleep 20
stop_gateway
used=$(seconds_used "$u2")
(( used >= 19 && used <= 23 )) || fail "stage 4 (5): the gateway saved $used s used when it stopped, want about 20"
sleep 60
start_gateway
wait_until 10 logged_in "$client_ip" || fail "stage 4 (5): the session did not come back after the restart"
sleep 12
after=$(seconds_used "$u2")
(( after - used <= 25 )) || fail "stage 4 (5): $after s used 12 s after the restart, from $used: the 60 s off counted"
pass "stage 4 (5): connected 20 s, the gateway saved $used s when it stopped; 60 s off and 12 s after its restart, $after s, not 80 or more"

# Stage 4 (3) and (9): an hour of usage, paused after a minute with less
# than 20 KB: none on the client, about 5 KB on the second device (pings
# of 84 bytes every 2 s, both ways).
[[ $(portal_login 1 "$i1") == 303 ]] || fail "stage 4 (3): login with $i1"
[[ $(portal_login 2 "$i2") == 303 ]] || fail "stage 4 (9): login with $i2"
docker exec -d "$gw" ip netns exec client2 timeout 80 ping -q -i 2 1.1.1.1
both_ended() { session_ended "$i1" && session_ended "$i2"; }
wait_until 90 both_ended || fail "stage 4 (3, 9): the sessions without traffic, or with 5 KB a minute, did not end within 90 s"
for code in "$i1" "$i2"; do
  read -r reason took bytes <<<"$(last_session "$code" "end_reason, ended_at - started_at, bytes_up + bytes_down" | tr '|' ' ')"
  [[ $reason == idle ]] && (( took >= 60 && took <= 75 )) ||
    fail "stage 4 (3, 9): the session of $code ended with $reason after $took s, want idle after 60 to 75 s"
  [[ $code == "$i1" ]] && quiet=$took
  [[ $code == "$i2" ]] && { pinged=$took; pinged_bytes=$bytes; }
done
(( pinged_bytes > 2000 && pinged_bytes < 25000 )) || fail "stage 4 (9): the second device sent $pinged_bytes bytes, want about 5 KB a minute"
(( $(seconds_used "$i1") >= 60 )) || fail "stage 4 (3): the idle minute did not count: $(seconds_used "$i1") s used"
pass "stage 4 (3): without traffic, the session paused (idle) after $quiet s, which counted"
pass "stage 4 (9): with $pinged_bytes bytes in $pinged s (under 20 KB a minute), the session paused (idle) after $pinged s"

# Stage 4 (4) and (9): no automatic pause with idle_pause_minutes = 0, nor
# with about 100 KB a minute (828-byte pings every second, both ways).
[[ $(portal_login 1 "$z0") == 303 ]] || fail "stage 4 (4): login with $z0"
[[ $(portal_login 2 "$i3") == 303 ]] || fail "stage 4 (9): login with $i3"
docker exec -d "$gw" ip netns exec client2 timeout 90 ping -q -s 800 -i 1 1.1.1.1
sleep 90
session_active "$z0" || fail "stage 4 (4): with idle_pause_minutes = 0, the session ended within 90 s: $(last_session "$z0" end_reason)"
session_active "$i3" || fail "stage 4 (9): with about 100 KB a minute, the session ended within 90 s: $(last_session "$i3" end_reason)"
busy=$(last_session "$i3" "bytes_up + bytes_down")
(( busy > 120000 )) || fail "stage 4 (9): the second device sent $busy bytes in 90 s, want about 150 KB"
pass "stage 4 (4): with idle_pause_minutes = 0, the session is still active after 90 s without traffic"
pass "stage 4 (9): with $busy bytes in 90 s (about 100 KB a minute), the session is still active"

# Stage 4 (6): a minute of usage, used 30 s, paused, then 30 s more.
[[ $(portal_login 1 "$m1") == 303 ]] || fail "stage 4 (6): login with $m1"
sleep 30
portal 1 -X POST http://10.10.0.1/pause >/dev/null
[[ $(last_session "$m1" end_reason) == paused ]] || fail "stage 4 (6): the first session ended with '$(last_session "$m1" end_reason)', want paused"
[[ $(portal_login 1 "$m1") == 303 ]] || fail "stage 4 (6): login again after the pause"
expired_m1() { [[ $(last_session "$m1" "coalesce(end_reason, '')") == expired ]]; }
wait_until 45 expired_m1 || fail "stage 4 (6): the second session did not end with expired within 45 s"
pass "stage 4 (6): a ticket of a minute in usage mode, used 30 s, paused, then used again, ended (expired) ${waited} s after the second login"

# Stage 4 (7): continuous mode has no Pause button; the gateway's own
# end-to-end test still checks its expiry.
[[ $(login_status "$client_ip" "${ten[8]}") == 303 ]] || fail "stage 4 (7): login with ${ten[8]}"
page=$(portal 1 http://10.10.0.1/)
[[ $page == *"Ou konekte"* && $page != *"/pause"* ]] || fail "stage 4 (7): the page in continuous mode: $page"
pass "stage 4 (7): in continuous mode the page has no Pause button"

# Stage 5: config (section 3.3). The gateway applied its site's config when
# it connected: the site's walled garden, empty, replaced the config file's.
api GET "/v1/gateways/$g3"
rev=$(field .site_config_rev)
wait_until 10 config_applied "$rev" || fail "stage 5: the gateway does not have its site's config rev $rev: $body"
config=$(gwdb "SELECT data FROM config")
printf '%s' "$config" | jq -e '.plans[] | select(.name == "10 min itilizasyon" and .time_mode == "usage" and
    .idle_pause_minutes == 5 and .idle_threshold_kb_per_min == 20)' >/dev/null ||
  fail "stage 5 (6): the gateway's config lacks the plan in usage mode: $config"
api PATCH "/v1/plans/$plan_id" '{"idle_pause_minutes": 7}'
[[ $status == 200 ]] || fail "stage 5 (6): PATCH plan: $status $body"
plan_changed() {
  gwdb "SELECT data FROM config" | jq -e --arg id "$plan_id" '.plans[] | select(.id == $id and .idle_pause_minutes == 7)' >/dev/null
}
wait_until 10 plan_changed || fail "stage 5 (6): the plan's change did not reach the gateway within 10 s"
pass "stage 5 (6): the plans reach the gateway in its config, with time_mode and idle_pause_minutes, and a plan's change within ${waited} s"

# Stage 5 (1) and (2): while the client downloads (1 MB at 50 KB/s), the
# walled garden gets example.com, and block_tethering goes off and on.
outside_reach && fail "stage 5 (1): example.com works before login, out of the walled garden"
docker exec -d "$gw" sh -c "ip netns exec client curl -s -o /dev/null -w '%{http_code} %{size_download}' --limit-rate 50k -m 60 \
  --interface $client_ip 'https://speed.cloudflare.com/__down?bytes=1000000' >/tmp/download.out 2>&1; echo \" exit \$?\" >>/tmp/download.out"
sleep 2
start=$(date +%s)
site_patch '{"walled_garden": ["example.com"]}'
wait_until 15 outside_reach || fail "stage 5 (1): example.com is not reachable before login 15 s after the API added it to the walled garden"
reached=$(($(date +%s) - start))
wait_until 5 config_applied "$rev" || fail "stage 5 (1): the controller has no config.ack ok of rev $rev: $body"
pass "stage 5 (1): ${reached} s after the API added example.com to the walled garden, a client not logged in reaches it, and the controller has the config.ack ok of rev $rev"

tethering_blocked && ! shared_ping || fail "stage 5: with block_tethering on, a ping with TTL 63 gets through"
site_patch '{"block_tethering": false}'
wait_until 10 config_applied "$rev" || fail "stage 5: block_tethering off was not applied: $body"
! tethering_blocked && shared_ping || fail "stage 5: with block_tethering off, a ping with TTL 63 is still blocked"
site_patch '{"block_tethering": true}'
wait_until 10 config_applied "$rev" || fail "stage 5: block_tethering on was not applied: $body"
tethering_blocked && ! shared_ping || fail "stage 5: with block_tethering on again, a ping with TTL 63 gets through"
pass "stage 5: block_tethering off lets a ping with TTL 63 (a shared connection) through, and on again blocks it"

download_done() { [[ $(gw cat /tmp/download.out 2>/dev/null) == *exit* ]]; }
wait_until 60 download_done || fail "stage 5 (2): the download did not end"
out=$(gw cat /tmp/download.out)
[[ $out == "200 1000000 exit 0" ]] || fail "stage 5 (2): the download during the changes: $out"
session_active "${ten[8]}" || fail "stage 5 (2): the session of ${ten[8]} ended during the changes"
pass "stage 5 (2): a client's download went on through the changes of walled garden and block_tethering ($out), and its session is still active"

# Stage 5 (3): a config the gateway cannot apply. The API refuses such a
# domain, so it goes into the database directly.
before=$rev
sql "UPDATE sites SET walled_garden = walled_garden || '{exa mple.org}'::text[] WHERE id = '$site'" >/dev/null
site_patch '{"block_tethering": true}'
refused() {
  api GET "/v1/gateways/$g3"
  [[ $(field .config_error) == 'walled_garden: invalid domain "exa mple.org"' && $(field .config_rev) == "$before" ]]
}
wait_until 10 refused || fail "stage 5 (3): the API does not show the gateway's refusal of rev $rev: $body"
[[ $(gwdb "SELECT rev FROM config") == "$before" ]] || fail "stage 5 (3): the gateway saved the config it refused"
outside_reach || fail "stage 5 (3): the gateway did not keep its previous walled garden"
pass "stage 5 (3): a config with an invalid domain (rev $rev) gets config.ack ok:false; the gateway keeps rev $before, with example.com in its walled garden, and the API shows \"$(field .config_error)\""
site_patch '{"walled_garden": ["example.com"]}'
wait_until 10 config_applied "$rev" || fail "stage 5 (3): the corrected config, rev $rev, was not applied: $body"

# Stage 5 (4) and (5): the config changes while the gateway is offline, and
# the gateway restarts meanwhile.
kept=$rev
upstream nft add table ip e2e_block
upstream nft add chain ip e2e_block forward '{ type filter hook forward priority 0; }'
upstream nft add rule ip e2e_block forward ip daddr "$ctrl_ip" drop
upstream nft add rule ip e2e_block forward ip saddr "$ctrl_ip" drop
site_patch '{"walled_garden": [], "block_tethering": false}'
stop_gateway
start_gateway
wait_until 10 logged_in "$client_ip" || fail "stage 5 (5): the session did not come back after the restart"
[[ $(gwdb "SELECT rev FROM config") == "$kept" ]] || fail "stage 5 (5): after a restart without its controller, the gateway has config rev $(gwdb "SELECT rev FROM config"), want $kept"
tethering_blocked || fail "stage 5 (5): after a restart without its controller, block_tethering is off"
wait_until 10 outside_reach || fail "stage 5 (5): after a restart without its controller, example.com is out of the walled garden"
pass "stage 5 (5): restarted without its controller, the gateway kept its last config (rev $kept): example.com in the walled garden, block_tethering on"
open_ip=$example_ip
upstream nft delete table ip e2e_block
wait_until 120 config_applied "$rev" || fail "stage 5 (4): the config changed while the gateway was offline, rev $rev, is not applied 120 s after the controller is back: $body"
reconnected=$waited
! tethering_blocked || fail "stage 5 (4): block_tethering is still on"
! outside_reach || fail "stage 5 (4): example.com still resolves to its address before login, out of the walled garden"
client curl -s -m 5 -o /dev/null --interface 10.10.0.51 --resolve "example.com:443:$open_ip" https://example.com &&
  fail "stage 5 (4): $open_ip, the address example.com had in the walled garden, is still open before login"
pass "stage 5 (4): the config changed while the gateway was offline (rev $rev) was applied ${reconnected} s after the controller was back: example.com left the walled garden at once, block_tethering is off"
site_patch '{"block_tethering": true}'
wait_until 10 config_applied "$rev" || fail "stage 5: block_tethering on was not applied: $body"

mark_gateway_log
stop_gateway
start_gateway NETACCESS_CLOCK_OFFSET=-8760h
year_ms=$((365 * 24 * 3600 * 1000))
wait_gateway "$g3" ".online and .clock_skew_ms > -$year_ms - 10000 and .clock_skew_ms < -$year_ms + 10000" 10 ||
  fail "the gateway a year behind is not online with clock_skew_ms about -$year_ms 10 s after its restart: $body"
skew=$(field .clock_skew_ms)
wait_gateway "$g3" ".last_heartbeat.time < \"2026\"" 5 || fail "no heartbeat from the gateway a year behind: $body"
first=$(field .last_heartbeat.time)
# Section 4.5: a login on the gateway a year behind.
[[ $(login_status "$client_ip" "${ten[7]}") == 303 ]] || fail "4.5: login with ${ten[7]} on the gateway a year behind"
# The server's ReadTimeout (30 s) must not end the WebSocket.
sleep 35
api GET "/v1/gateways/$g3"
[[ $(field .online) == true && $(field .last_heartbeat.time) != "$first" ]] || fail "no second heartbeat 35 s later: $body"
connections=$(gateway_log_since | grep -c "controller: connected to" || true)
[[ $connections == 1 ]] || fail "the gateway connected $connections times in 35 s, want 1"
pass "a gateway whose clock is a year behind (NETACCESS_CLOCK_OFFSET=-8760h) connects with its pin (clock_skew_ms $skew); its WebSocket outlives the server's 30 s ReadTimeout, with heartbeats every 30 s"
t7=$(ticket_id "${ten[7]}")
sessions_are "${ten[7]}" 1 || fail "4.5: the session of ${ten[7]} is not in the API"
[[ $(sql "SELECT activated_at >= created_at AND activated_at > now() - interval '2 minutes' AND activated_at <= now()
  FROM tickets WHERE id = '$t7'") == t ]] ||
  fail "4.5: ${ten[7]} has activated_at $(sql "SELECT activated_at FROM tickets WHERE id = '$t7'"), want the login's time by the controller's clock"
[[ $(sql "SELECT started_at < now() - interval '300 days' FROM sessions WHERE ticket_id = '$t7'") == t ]] ||
  fail "4.5: the session's started_at is not the gateway's: $(sql "SELECT started_at FROM sessions WHERE ticket_id = '$t7'")"
# The sessions of ${ten[9]} in stage 3 (3) started 2 hours ago, before it
# existed.
[[ $(sql "SELECT activated_at = created_at FROM tickets WHERE code = '${ten[9]}'") == t ]] ||
  fail "4.5: ${ten[9]}, whose sessions say they started before it existed, has activated_at $(sql "SELECT activated_at FROM tickets WHERE code = '${ten[9]}'")"
pass "section 4.5: a login on the gateway a year behind gave ${ten[7]} an activated_at corrected by the clock skew ($(sql "SELECT activated_at FROM tickets WHERE id = '$t7'")); the session keeps the gateway's started_at; ${ten[9]}, whose sessions say they started before it existed, was activated at its created_at"

# A controller restored from a backup older than the adoption does not know
# the gateway: it answers 401, which does not revoke the gateway. The gateway
# restarts with its clock right again.
mark_gateway_log
stop_gateway
sql "CREATE TABLE gateway_backup AS SELECT * FROM gateways WHERE id = '$g3';
  CREATE TABLE sessions_backup AS SELECT * FROM sessions WHERE gateway_id = '$g3';
  CREATE TABLE usage_backup AS SELECT * FROM usage WHERE gateway_id = '$g3';
  DELETE FROM usage WHERE gateway_id = '$g3'; DELETE FROM sessions WHERE gateway_id = '$g3';
  DELETE FROM gateways WHERE id = '$g3'" >/dev/null
docker restart "$ctrl" >/dev/null
wait_healthy
start_gateway
wait_gateway_log "the controller does not know this gateway's token (HTTP 401)" || fail "401: the gateway's log does not show the 401"
[[ $(gateway_log_since) == *"connecting again in 1h0m0s"* ]] || fail "401: the gateway does not wait an hour: $(gateway_log_since | tail -5)"
[[ $(gwdb "SELECT token IS NOT NULL AND revoked_at IS NULL FROM controller") == 1 ]] || fail "401: the gateway dropped its token"
[[ $(login_status "$client_ip" "${ten[4]}") == 303 ]] || fail "401: login with a ticket the gateway has"
logged_in "$client_ip" || fail "401: the portal does not show the session"
sql "INSERT INTO gateways SELECT * FROM gateway_backup; INSERT INTO sessions SELECT * FROM sessions_backup;
  INSERT INTO usage SELECT * FROM usage_backup; DROP TABLE gateway_backup, sessions_backup, usage_backup" >/dev/null
stop_gateway
start_gateway
wait_gateway "$g3" .online 10 || fail "401: the gateway is not online once the controller knows it again"
pass "401: a controller that lost the gateway's row answers 401; the gateway keeps its token and tickets, logins go on, it tries again every hour, and it is back online once the row is restored"

token=$(gwdb "SELECT token FROM controller")
mark_gateway_log
api POST "/v1/gateways/$g3/revoke"
[[ $status == 200 && $(field .status) == revoked ]] || fail "(9) revoke: $status $body"
wait_gateway_log "the controller revoked this gateway" || fail "(9) the gateway's log does not show the revocation"
[[ $(gwdb "SELECT token IS NULL AND revoked_at IS NOT NULL FROM controller") == 1 ]] || fail "(9) the gateway kept its token"
[[ $(gwdb "SELECT count(*) FROM tickets WHERE activated_at IS NULL") == 0 ]] || fail "(9) the gateway kept tickets no one used"
logged_in "$client_ip" || fail "(9) the active session ended"
login_page 10.10.0.51 "${ten[5]}" | grep -q "Gateway sa a pa aktive." || fail "(9) a new login was not refused"
[[ $(audited gateway.revoke "gateway:$g3") == 1 ]] || fail "(9) no gateway.revoke in audit_log"
mark_gateway_log
stop_gateway
start_gateway
wait_gateway_log "this gateway was revoked" || fail "(9) after a restart the gateway forgot it was revoked"
login_page 10.10.0.51 "${ten[5]}" | grep -q "Gateway sa a pa aktive." || fail "(9) a new login was accepted after a restart"
pass "(9) after Revoke the gateway gets error revoked and close 4001, drops its token and its unused tickets, the active session goes on, new logins get \"Gateway sa a pa aktive.\" (also after a restart), and audit_log has gateway.revoke"

# Cloud mode: a certificate from a test CA, which the gateway trusts through
# SSL_CERT_FILE. With "tls": "self", the controller serves the certificate it
# finds next to its key when it is for its hosts; Let's Encrypt itself is
# tested by hand.
docker exec "$ctrl" sh -c "set -e; mkdir -p /tmp/ca; cd /tmp/ca
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -keyout ca.key -out ca.pem -days 2 -subj '/CN=NetAccess Test CA' 2>/dev/null
  openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -out tls.key
  openssl req -new -key tls.key -subj '/CN=NetAccess Controller' -out tls.csr
  printf 'subjectAltName=IP:$ctrl_ip,DNS:localhost,IP:127.0.0.1\nextendedKeyUsage=serverAuth\n' >ext
  openssl x509 -req -in tls.csr -CA ca.pem -CAkey ca.key -CAcreateserial -days 2 -extfile ext -out tls.crt 2>/dev/null
  cp tls.key tls.crt $key_dir/"
docker restart "$ctrl" >/dev/null
wait_healthy
issuer=$(docker exec "$ctrl" sh -c 'openssl s_client -connect localhost:443 </dev/null 2>/dev/null | openssl x509 -noout -issuer')
[[ $issuer == *"NetAccess Test CA"* ]] || fail "(5) the controller serves a certificate from '$issuer'"
docker exec "$ctrl" cat /tmp/ca/ca.pem | docker exec -i "$gw" sh -c 'cat >/ca.pem'
add_gateway "Gateway 4"
g4=$gid
out=$(docker exec "$gw" env SSL_CERT_FILE=/ca.pem netaccess-gateway adopt -controller "https://$ctrl_ip" -code "$code" </dev/null 2>&1) ||
  fail "(5) adopt without a pin from a controller with a CA certificate: $out"
[[ $out == *Adopted* && $out != *"pin is"* ]] || fail "(5) adopt asked about the pin: $out"
[[ $(gwdb "SELECT gateway_id || ' [' || pin || ']' FROM controller") == "$g4 []" ]] || fail "(5) the gateway stored a pin"
stop_gateway
start_gateway SSL_CERT_FILE=/ca.pem
wait_gateway "$g4" ".online and .tickets_rev == .site_tickets_rev" 30 || fail "(5) the gateway is not online and synced 30 s after its restart: $body"
# The site's 5023 tickets, but the revoked one, the one past its valid_until,
# the 3 of a minute, and those of stage 4 past their valid_until ($uv) or
# used up ($m1). ${ten[9]}, whose sessions of stage 3 (3) started 2 hours
# ago, is not finished: the controller does not activate a ticket before it
# existed (section 4.5).
[[ $(gwdb "SELECT count(*) FROM tickets") == 5016 ]] || fail "(5) the new gateway has $(gwdb "SELECT count(*) FROM tickets") tickets, want 5016"
[[ $(login_status "$client_ip" "${ten[5]}") == 303 ]] || fail "(5) logins are still refused after a new adoption"
pass "(5) with a certificate from a CA the gateway trusts, adopt without -pin asks nothing and keeps no pin; the gateway is online and has the site's 5016 unfinished tickets in ${waited} s, and logins work again"
[[ $(login_status "$client_ip" "${ten[7]}") == 303 ]] || fail "4.5: gateway 4, whose clock is right, refuses ${ten[7]}, used on the gateway a year behind"
pass "section 4.5: gateway 4, whose clock is right, accepts ${ten[7]}, which the gateway a year behind activated"

# Stage 3, section 4.4: ${ten[2]}, used on gateway 3, now on gateway 4 too.
t2=$(ticket_id "${ten[2]}")
(( $(sql "SELECT sum(bytes_down) FROM sessions WHERE ticket_id = '$t2'") > 100000 )) || fail "4.4: ${ten[2]} has no bytes on gateway 3"
elsewhere=$(sql "SELECT sum(seconds) || ' ' || sum(bytes_up + bytes_down) || ' ' || extract(epoch FROM max(started_at))::bigint
  FROM sessions WHERE ticket_id = '$t2'")
rev=$(sql "SELECT rev FROM tickets WHERE id = '$t2'")
[[ $(login_status "$client_ip" "${ten[2]}") == 303 ]] || fail "4.4: login with ${ten[2]} on gateway 4"
new_rev() { (( $(sql "SELECT rev FROM tickets WHERE id = '$t2'") > rev )); }
wait_until 10 new_rev || fail "4.4: ${ten[2]} got no new rev once used on a second gateway"
rev=$(sql "SELECT rev FROM tickets WHERE id = '$t2'")
wait_gateway "$g4" ".tickets_rev >= $rev" 10 || fail "4.4: gateway 4 did not store rev $rev: $body"
got=$(gwdb "SELECT seconds_elsewhere || ' ' || bytes_elsewhere || ' ' || replaced_at FROM tickets WHERE code = '${ten[2]}'")
[[ $got == "$elsewhere" ]] || fail "4.4: gateway 4 has '$got' of ${ten[2]} used elsewhere, want gateway 3's '$elsewhere'"
pass "section 4.4: once ${ten[2]} of gateway 3 was used on gateway 4 too, it got a new rev, and gateway 4 got its use on gateway 3 (seconds, bytes, last start: $elsewhere)"

# A gateway offline when it is revoked learns it when it connects again.
mark_gateway_log
stop_gateway
api POST "/v1/gateways/$g4/revoke"
[[ $status == 200 ]] || fail "revoke the offline gateway: $status $body"
start_gateway SSL_CERT_FILE=/ca.pem
wait_gateway_log 'the controller revoked this gateway (error "gateway revoked")' || fail "the offline gateway did not learn it was revoked"
[[ $(gwdb "SELECT token IS NULL FROM controller") == 1 ]] || fail "the gateway revoked offline kept its token"
login_page 10.10.0.53 "${ten[6]}" | grep -q "Gateway sa a pa aktive." || fail "the gateway revoked offline accepts new logins"
pass "a gateway revoked while offline gets error revoked (and close 4001), not a 401, when it connects again, and refuses new logins"

# Stage 2 (8): a new gateway gets only the tickets that are not finished.
api POST /v1/sites '{"name": "WiFi Test 2"}'
[[ $status == 201 ]] || fail "stage 2 (8): create site: $status $body"
site2=$(field .id)
api POST /v1/plans '{"name": "100 MB", "minutes": 60, "data_mb": 100}'
[[ $status == 201 ]] || fail "stage 2 (8): create plan: $status $body"
create_batch "$site2" "$(field .id)" 100
hundred=("${codes[@]}")
for i in $(seq 0 19); do
  api POST "/v1/tickets/${hundred[$i]}/revoke"
  [[ $status == 200 ]] || fail "stage 2 (8): revoke ${hundred[$i]}: $status $body"
done
used_up=$(printf "'%s'," "${hundred[@]:20:20}")
sql "UPDATE tickets SET activated_at = now(), bytes_used = 100 * 1048576 WHERE code IN (${used_up%,})" >/dev/null
add_gateway "Gateway 5" "$site2"
g5=$gid
out=$(docker exec "$gw" env SSL_CERT_FILE=/ca.pem netaccess-gateway adopt -controller "https://$ctrl_ip" -code "$code" </dev/null 2>&1) ||
  fail "stage 2 (8): adopt: $out"
stop_gateway
start_gateway SSL_CERT_FILE=/ca.pem
wait_gateway "$g5" ".online and .tickets_rev == .site_tickets_rev" 30 || fail "stage 2 (8): the new gateway is not online and synced: $body"
[[ $(gwdb "SELECT count(*) FROM tickets") == 60 ]] || fail "stage 2 (8): the new gateway has $(gwdb "SELECT count(*) FROM tickets") tickets, want 60"
finished=$(printf "'%s'," "${hundred[@]:0:40}")
[[ $(gwdb "SELECT count(*) FROM tickets WHERE code IN (${finished%,})") == 0 ]] || fail "stage 2 (8): the new gateway got finished tickets"
pass "stage 2 (8): of a site's 100 tickets, 20 revoked and 20 used up, a new gateway got exactly the 60 others"

# Stage 2 (9): the gateway deletes tickets finished for more than 30 days
# whose valid_until passed.
old=${hundred[40]} recent=${hundred[41]}
day=86400
gwdb "UPDATE tickets SET activated_at = unixepoch() - 40 * $day, finished_at = unixepoch() - 31 * $day,
    valid_until = unixepoch() - $day WHERE code = '$old';
  UPDATE tickets SET activated_at = unixepoch() - 40 * $day, finished_at = unixepoch() - 29 * $day WHERE code = '$recent'"
mark_gateway_log
stop_gateway
start_gateway SSL_CERT_FILE=/ca.pem
wait_gateway_log "deleted 1 tickets finished for more than" || fail "stage 2 (9): the gateway did not delete the old ticket"
login_page 10.10.0.53 "$old" | grep -q "Kòd sa a pa bon." || fail "stage 2 (9): the ticket finished 31 days ago is still known"
login_page 10.10.0.53 "$recent" | grep -q "Tikè sa a ekspire." || fail "stage 2 (9): the ticket finished 29 days ago"
pass "stage 2 (9): after a restart, the ticket finished 31 days ago is gone (\"Kòd sa a pa bon.\"), the one finished 29 days ago is still there (\"Tikè sa a ekspire.\")"

echo "ALL PASSED"
