#!/usr/bin/env bash
# End-to-end test of the dashboard (docs/controller-konsepsyon.md, stage 7):
# Postgres and the controller, each in a Docker container on their own
# network, and curl, from inside the controller's container, as the browser.
# It needs no gateway. The script runs on the host and sticks to bash 3.2
# (macOS).
set -euo pipefail
cd "$(dirname "$0")/.."

run=netaccess-e2e-dashboard-$$
net=$run
pg=$run-postgres
ctrl=$run-controller
image=netaccess-controller-dashboard-e2e

pass() { echo "PASS: $*"; }
fail() {
  echo "FAIL: $*" >&2
  echo "--- controller log" >&2
  docker logs "$ctrl" 2>&1 | tail -20 >&2 || true
  exit 1
}
cleanup() {
  docker rm -f "$ctrl" "$pg" >/dev/null 2>&1 || true
  docker network rm "$net" >/dev/null 2>&1 || true
}
trap cleanup EXIT

sql() { docker exec "$pg" psql -U postgres -d netaccess -Atc "$1"; }

# page JAR METHOD PATH [curl args...] calls the dashboard as the browser whose
# cookies are in JAR, and sets $status, $body and $location.
page() {
  local jar=$1 method=$2 path=$3 out
  shift 3
  out=$(docker exec "$ctrl" curl -sk -b "/tmp/$jar" -c "/tmp/$jar" -D /tmp/headers -X "$method" \
    -w '\n%{http_code}' "$@" "https://localhost$path") || fail "curl $method $path"
  status=$(printf '%s' "$out" | tail -n 1)
  body=$(printf '%s' "$out" | sed '$d')
  location=$(docker exec "$ctrl" cat /tmp/headers | tr -d '\r' | sed -n 's/^[Ll]ocation: *//p')
}
# new_browser JAR empties the cookies of JAR.
new_browser() { docker exec "$ctrl" sh -c ": > /tmp/$1"; }
# token prints the CSRF token of the first form of the last page.
token() {
  local re='name="csrf" value="([^"]+)"'
  [[ $body =~ $re ]] || fail "no CSRF token in the page: $body"
  printf '%s' "${BASH_REMATCH[1]}"
}
# session JAR prints the session cookie of JAR.
session() { docker exec "$ctrl" awk '$6 == "netaccess_session" { print $7 }' "/tmp/$1"; }
session_rows() { sql "SELECT count(*) FROM user_sessions WHERE token_hash = sha256(convert_to('$1', 'UTF8'))"; }
# me COOKIE prints the status of /v1/me with the session cookie COOKIE.
me() { docker exec "$ctrl" curl -sk -o /dev/null -w '%{http_code}' -H "Cookie: netaccess_session=$1" https://localhost/v1/me; }
# login JAR EMAIL PASSWORD logs in with the login form, in a new browser.
login() {
  new_browser "$1"
  page "$1" GET /login
  [[ $status == 200 ]] || fail "login page: $status $body"
  page "$1" POST /login --data-urlencode "csrf=$(token)" --data-urlencode "email=$2" --data-urlencode "password=$3"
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

docker network create "$net" >/dev/null
docker run -d --name "$pg" --network "$net" --network-alias postgres \
  -e POSTGRES_PASSWORD=test -e POSTGRES_DB=netaccess postgres:17-alpine >/dev/null
# During its first setup Postgres listens on a socket only, so wait for TCP.
for _ in $(seq 60); do
  docker exec "$pg" pg_isready -q -h 127.0.0.1 -U postgres && break
  sleep 0.5
done
docker exec "$pg" pg_isready -q -h 127.0.0.1 -U postgres || fail "Postgres did not start"
docker run -d --name "$ctrl" --network "$net" "$image" >/dev/null
wait_healthy
printf 'correct horse battery\n' |
  docker exec -i "$ctrl" netaccess-controller admin create -org "WiFi Test" -email admin@example.com >/dev/null

# Stage 7 (1): login.
login owner admin@example.com "correct horse battery"
[[ $status == 303 && $location == /sites ]] || fail "stage 7 (1): login: $status to '$location' $body"
[[ -n $(session owner) ]] || fail "stage 7 (1): the login set no session cookie"
page owner GET /sites
[[ $status == 200 && $body == *"Poko gen sit."* && $body == *"Nouvo sit"* ]] || fail "stage 7 (1): sites page: $status $body"
[[ $(sql "SELECT count(*) FROM audit_log WHERE action = 'user.login'") == 1 ]] || fail "stage 7 (1): no user.login in audit_log"
new_browser nobody
page nobody GET /sites
[[ $status == 303 && $location == /login ]] || fail "stage 7 (1): /sites without login: $status to '$location'"
pass "stage 7 (1): the login form logs in (303 to /sites, session cookie, user.login in audit_log); without login, pages go to /login"

# Stage 7 (2): a form without its CSRF token is refused.
page owner POST /sites --data-urlencode "name=WiFi Delmas 33"
[[ $status == 403 ]] || fail "stage 7 (2): create site without a CSRF token: $status"
page owner POST /sites --data-urlencode "csrf=made-up" --data-urlencode "name=WiFi Delmas 33"
[[ $status == 403 ]] || fail "stage 7 (2): create site with a wrong CSRF token: $status"
[[ $(sql "SELECT count(*) FROM sites") == 0 ]] || fail "stage 7 (2): a form without its CSRF token created a site"
new_browser nobody
page nobody POST /login --data-urlencode "email=admin@example.com" --data-urlencode "password=correct horse battery"
[[ $status == 403 && -z $(session nobody) ]] || fail "stage 7 (2): login without a CSRF token: $status, cookie '$(session nobody)'"
[[ $(sql "SELECT count(*) FROM audit_log WHERE action = 'user.login'") == 1 ]] || fail "stage 7 (2): a login without its CSRF token was recorded"
pass "stage 7 (2): forms without their CSRF token, or with a wrong one, get 403 and change nothing (site, login)"

page owner GET /sites
page owner POST /sites --data-urlencode "csrf=$(token)" --data-urlencode "name=WiFi Delmas 33"
[[ $status == 303 && $location == /sites/* ]] || fail "create site: $status to '$location' $body"
site=${location#/sites/}
[[ $(sql "SELECT name FROM sites WHERE id = '$site'") == "WiFi Delmas 33" ]] || fail "the site is not in Postgres"

# Stage 7 (5): the page of a new gateway gives the adopt command, with the
# pin of the controller.
page owner GET "/sites/$site"
page owner POST "/sites/$site/gateways" --data-urlencode "csrf=$(token)" --data-urlencode "name=Gateway 1"
[[ $status == 201 ]] || fail "stage 7 (5): add gateway: $status $body"
pin=$(docker exec "$ctrl" netaccess-controller pin)
re='-code ([2-9A-HJ-NP-Z]{4}-[2-9A-HJ-NP-Z]{4}) -pin ([A-Z2-7-]+)'
[[ $body =~ $re ]] || fail "stage 7 (5): no adopt command with a code and a pin: $body"
[[ ${BASH_REMATCH[2]} == "$pin" ]] || fail "stage 7 (5): the page gives pin ${BASH_REMATCH[2]}, netaccess-controller pin says $pin"
[[ $body == *"sudo netaccess-gateway adopt -controller https://10.231.77.10 -code ${BASH_REMATCH[1]} -pin $pin"* ]] ||
  fail "stage 7 (5): adopt command: $body"
[[ $(sql "SELECT count(*) FROM gateways WHERE site_id = '$site' AND status = 'pending'") == 1 ]] || fail "stage 7 (5): no pending gateway"
gid=$(sql "SELECT id FROM gateways WHERE site_id = '$site'")
page owner GET "/sites/$site/gateways"
[[ $status == 200 && $body == *"Gateway 1"* && $body == *"Ap tann adopsyon"* && $body != *"<html"* ]] ||
  fail "stage 7 (5): gateways fragment: $status $body"
pass "stage 7 (5): the new gateway's page gives the adopt command with the pin of netaccess-controller pin ($pin), and the site lists it as pending"

page owner GET /plans
page owner POST /plans --data-urlencode "csrf=$(token)" --data-urlencode "name=60 minit" --data-urlencode "time_mode=continuous" \
  --data-urlencode "duration=1" --data-urlencode "unit=h" --data-urlencode "price_htg=50" --data-urlencode "data_mb=0" \
  --data-urlencode "down_kbps=2000" --data-urlencode "up_kbps=500" --data-urlencode "idle_pause_minutes=5" \
  --data-urlencode "idle_threshold_kb_per_min=20"
[[ $status == 303 ]] || fail "create plan: $status $body"
plan=$(sql "SELECT id FROM plans WHERE name = '60 minit' AND minutes = 60 AND price_htg = 50 AND down_kbps = 2000")
[[ -n $plan ]] || fail "the plan is not in Postgres"

sql "INSERT INTO users (organization_id, email, password_hash, role)
  SELECT organization_id, 'seller@example.com', password_hash, 'seller' FROM users WHERE email = 'admin@example.com'" >/dev/null
login seller seller@example.com "correct horse battery"
[[ $status == 303 ]] || fail "seller login: $status $body"

# Stage 7 (3) and (4): a seller creates and prints a batch.
page seller GET "/sites/$site"
[[ $status == 200 && $body != *"Ajoute yon gateway"* ]] || fail "stage 7 (3): a seller is offered to add a gateway"
page seller POST "/sites/$site/batches" --data-urlencode "csrf=$(token)" --data-urlencode "plan_id=$plan" --data-urlencode "count=10"
[[ $status == 303 && $location == /batches/*/print ]] || fail "stage 7 (3): a seller creates a batch: $status to '$location' $body"
print=$location
batch=${print#/batches/}
batch=${batch%/print}
[[ $(sql "SELECT count(*) FROM tickets WHERE batch_id = '$batch' AND price_htg = 50") == 10 ]] || fail "stage 7 (3): the batch does not have 10 tickets at 50 HTG"
[[ $(sql "SELECT printed_at IS NULL FROM ticket_batches WHERE id = '$batch'") == t ]] || fail "stage 7 (4): printed_at set before the print"
page seller GET "$print"
[[ $status == 200 && $body == *"10 tikè 60 minit"* && $body == *"50 HTG"* && $body == *"Valid jiska "* ]] ||
  fail "stage 7 (4): print page: $status $body"
for code in $(sql "SELECT code FROM tickets WHERE batch_id = '$batch'"); do
  [[ $body == *"<div class=\"t-code\">${code:0:4}-${code:4}</div>"* ]] || fail "stage 7 (4): the print page lacks ticket $code"
done
[[ $(printf '%s' "$body" | grep -c 'class="t-code"') == 10 ]] || fail "stage 7 (4): the print page does not have 10 tickets"
first=$(sql "SELECT printed_at FROM ticket_batches WHERE id = '$batch'")
[[ -n $first ]] || fail "stage 7 (4): the print did not set printed_at"
[[ $(sql "SELECT count(*) FROM audit_log WHERE action = 'ticket_batch.print' AND target = 'ticket_batch:$batch'") == 1 ]] ||
  fail "stage 7 (4): no ticket_batch.print in audit_log"
page seller GET "$print"
[[ $(sql "SELECT printed_at FROM ticket_batches WHERE id = '$batch'") == "$first" ]] || fail "stage 7 (4): a second print changed printed_at"
[[ $(sql "SELECT count(*) FROM audit_log WHERE action = 'ticket_batch.print' AND target = 'ticket_batch:$batch'") == 2 ]] ||
  fail "stage 7 (4): the second print is not in audit_log"
pass "stage 7 (4): the first print sets printed_at, a second keeps it; each is in audit_log; the page has the 10 codes, the plan, the price and valid_until"

# Stage 7 (3): a seller gets 403 on what only admins do.
code1=$(sql "SELECT code FROM tickets WHERE batch_id = '$batch' ORDER BY code LIMIT 1")
page seller GET "/sites/$site"
seller_token=$(token)
page seller POST "/sites/$site/gateways" --data-urlencode "csrf=$seller_token" --data-urlencode "name=Gateway 2"
[[ $status == 403 ]] || fail "stage 7 (3): a seller adds a gateway: $status"
page seller POST "/tickets/$code1/revoke" --data-urlencode "csrf=$seller_token"
[[ $status == 403 ]] || fail "stage 7 (3): a seller revokes a ticket: $status"
out=$(docker exec "$ctrl" curl -sk -o /dev/null -w '%{http_code}' -X POST -H "Cookie: netaccess_session=$(session seller)" \
  "https://localhost/v1/gateways/$gid/revoke")
[[ $out == 403 ]] || fail "stage 7 (3): a seller revokes a gateway: $out"
[[ $(sql "SELECT count(*) FROM gateways WHERE status = 'pending'") == 1 && $(sql "SELECT count(*) FROM tickets WHERE revoked_at IS NOT NULL") == 0 ]] ||
  fail "stage 7 (3): a seller changed a gateway or a ticket"
pass "stage 7 (3): a seller creates and prints a batch, and gets 403 on adding a gateway, revoking a ticket and revoking a gateway"

page owner GET "/tickets?code=$(printf '%s' "${code1:0:4}-${code1:4}" | tr 'A-Z' 'a-z')"
[[ $status == 200 && $body == *"Poko itilize"* ]] || fail "ticket page: $status $body"
page owner POST "/tickets/$code1/revoke" --data-urlencode "csrf=$(token)"
[[ $status == 303 && $location == "/tickets?code=$code1" ]] || fail "revoke ticket: $status to '$location'"
[[ $(sql "SELECT revoked_at IS NOT NULL FROM tickets WHERE code = '$code1'") == t ]] || fail "the ticket is not revoked"
[[ $(sql "SELECT count(*) FROM audit_log WHERE action = 'ticket.revoke' AND target = 'ticket:$code1'") == 1 ]] || fail "no ticket.revoke in audit_log"
page owner GET "$location"
[[ $body == *'<span class="st st-revoked">Anile</span>'* ]] || fail "the ticket page does not say the ticket is revoked: $body"
pass "the ticket page finds a ticket typed in lower case with its dash, and an owner revokes it (ticket.revoke in audit_log)"

# Stage 7 (6): logout.
cookie=$(session owner)
page owner GET /sites
page owner POST /logout --data-urlencode "csrf=$(token)"
[[ $status == 303 && $location == /login && -z $(session owner) ]] || fail "stage 7 (6): logout: $status to '$location'"
[[ $(me "$cookie") == 401 ]] || fail "stage 7 (6): the cookie still works after logout"
[[ $(session_rows "$cookie") == 0 ]] || fail "stage 7 (6): the user_sessions row is still there"
pass "stage 7 (6): after logout the cookie gets 401, and its user_sessions row is gone"

# Stage 7 (7): the daily job deletes expired dashboard sessions.
login old admin@example.com "correct horse battery"
login current admin@example.com "correct horse battery"
old=$(session old) current=$(session current)
sql "UPDATE user_sessions SET expires_at = now() - interval '1 minute' WHERE token_hash = sha256(convert_to('$old', 'UTF8'))" >/dev/null
docker restart "$ctrl" >/dev/null
wait_healthy
[[ $(session_rows "$old") == 0 ]] || fail "stage 7 (7): the expired session is still there after the cleanup"
[[ $(session_rows "$current") == 1 && $(me "$current") == 200 ]] || fail "stage 7 (7): the cleanup deleted a valid session"
[[ $(docker logs "$ctrl" 2>&1) == *"deleted 1 expired dashboard sessions"* ]] || fail "stage 7 (7): the log does not tell the cleanup"
pass "stage 7 (7): at start the controller deleted the expired dashboard session, and kept the valid one"

# Light on 3G: pages and static files are gzipped, and static files cached.
re='src="(/static/htmx.min.js[?]v=[0-9a-f]+)"'
page current GET /sites
[[ $body =~ $re ]] || fail "the page loads no htmx"
# HTTP/2 sends header names in lower case.
headers=$(docker exec "$ctrl" curl -sk -o /dev/null -D - -H 'Accept-Encoding: gzip' "https://localhost${BASH_REMATCH[1]}" |
  tr -d '\r' | tr 'A-Z' 'a-z')
[[ $headers == *"content-encoding: gzip"* && $headers == *"immutable"* ]] || fail "htmx is not gzipped and cached: $headers"
pass "htmx is in the binary, gzipped and cached for a year"

echo "ALL PASSED"
