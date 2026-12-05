#!/usr/bin/env bash
# End-to-end test of stage 0: Postgres and the controller, each in a Docker
# container on their own network. It runs on the host and drives the
# containers with docker exec, so it sticks to bash 3.2 (macOS).
set -euo pipefail
cd "$(dirname "$0")/.."

run=netaccess-e2e-$$
net=$run
pg=$run-postgres
ctrl=$run-controller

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

docker network create "$net" >/dev/null
docker run -d --name "$pg" --network "$net" --network-alias postgres \
  -e POSTGRES_PASSWORD=test -e POSTGRES_DB=netaccess postgres:17-alpine >/dev/null
# During its first setup Postgres listens on a socket only, so wait for TCP.
for _ in $(seq 60); do
  docker exec "$pg" pg_isready -q -h 127.0.0.1 -U postgres && break
  sleep 0.5
done
docker exec "$pg" pg_isready -q -h 127.0.0.1 -U postgres || fail "Postgres did not start"

docker run -d --name "$ctrl" --network "$net" netaccess-controller-e2e >/dev/null
wait_healthy

want_tables="audit_log gateways organizations plans sessions sites ticket_batches tickets usage user_sessions users"
tables=$(sql "SELECT string_agg(table_name, ' ' ORDER BY table_name COLLATE \"C\") FROM information_schema.tables
  WHERE table_schema = 'public' AND table_name <> 'schema_migrations'")
[[ $tables == "$want_tables" ]] || fail "tables after the migrations: '$tables', want '$want_tables'"
files=$(ls internal/store/migrations/*.sql | wc -l | tr -d ' ')
applied=$(sql "SELECT count(*) FROM schema_migrations")
[[ $applied == "$files" ]] || fail "$applied migrations recorded, want $files"
docker logs "$ctrl" 2>&1 | grep -q "store: $files migrations applied" || fail "the log does not say $files migrations were applied"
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
docker logs "$ctrl" 2>&1 | grep -q "store: 0 migrations applied" || fail "after the restart the log does not say 0 migrations were applied"
pass "after a restart no migration ran again, and /healthz answers 200"

pin2=$(docker exec "$ctrl" netaccess-controller pin)
served=$(served_pin)
[[ $pin2 == "$pin" && $served == "$pin" ]] || fail "the pin changed across the restart: $pin -> $pin2 (served: $served)"
request GET /v1/me -H "Cookie: $cookie"
[[ $status == 200 ]] || fail "the session stopped working after the restart: $status $body"
pass "after a restart the pin is the same ($pin), and the session still works"

echo "ALL PASSED"
