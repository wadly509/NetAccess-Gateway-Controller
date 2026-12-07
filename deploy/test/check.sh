#!/bin/bash
# Checks the install scripts in the test container of test/run.sh, as root,
# with systemd as PID 1 and apt fetching the packages from the Internet:
#
# 1. shellcheck finds nothing in the scripts.
# 2. install-controller.sh in cloud mode (acme): Postgres, the database, the
#    system user, the config, the service on port 443 without root.
# 3. install-all-in-one.sh on the same machine, after the cloud config is
#    removed: the gateway, and the controller in local mode on the database
#    of step 2. First it refuses an interface that does not exist, and to
#    start the gateway from an SSH session.
# 4. The gateway adopts the controller at https://127.0.0.1 and comes online.
# 5. A second run changes neither the configs nor the pin.
# 6. netaccess-backup, then the restore of docs/enstalasyon.md: the pin, the
#    owner's login and the gateway's adoption come back.
set -euo pipefail
cd /opt/netaccess

ctrl_user=netaccess-controller
ctrl_conf=/etc/netaccess/controller.json
ctrl_data=/var/lib/netaccess-controller
gw_conf=/etc/netaccess/gateway.json
gw_data=/var/lib/netaccess

pass() { echo "PASS: $*"; }
fail() {
  echo "FAIL: $*" >&2
  local u
  for u in netaccess-controller netaccess-gateway netaccess-backup postgresql@17-main; do
    echo "--- journalctl -u $u" >&2
    journalctl -u "$u" -n 15 --no-pager >&2 || true
  done
  exit 1
}

# run_install SCRIPT [ARGS...] runs an install script, its output in a log that
# shows when it fails.
run_install() {
  "$@" >/root/install.log 2>&1 || {
    tail -n 40 /root/install.log >&2
    fail "$*"
  }
}

# api METHOD PATH [JSON] calls the controller and sets $status and $body.
# The login cookie lives in /root/jar.
api() {
  local out args=(-sk -b /root/jar -c /root/jar -X "$1" -w '\n%{http_code}')
  [[ -z ${3:-} ]] || args+=(-H 'Content-Type: application/json' -d "$3")
  out=$(curl "${args[@]}" "https://127.0.0.1$2") || fail "curl $1 $2"
  status=${out##*$'\n'}
  body=${out%$'\n'*}
}

# has FILE TEXT... reports whether FILE contains each TEXT.
has() {
  local file=$1 text
  shift
  for text in "$@"; do
    grep -qF -- "$text" "$file" || return 1
  done
}

# field KEY prints the value of KEY in the JSON $body.
field() { sed -nE 's/.*"'"$1"'":"?([^",}]*)"?.*/\1/p' <<<"$body"; }

sql() { runuser -u postgres -- psql -XAtq -d netaccess -c "$1"; }
get_pin() { runuser -u "$ctrl_user" -- netaccess-controller pin; }
main_user() { stat -c %U "/proc/$(systemctl show -p MainPID --value "$1")"; }

login() {
  api POST /v1/login '{"email": "admin@example.com", "password": "correct horse battery"}'
  [[ $status == 200 ]] || fail "login: $status $body"
}

# wait_online waits for the gateway to show online on the controller. After a
# restart of the controller, the gateway waits up to a minute to reconnect.
wait_online() {
  for _ in $(seq 90); do
    api GET "/v1/gateways/$gw_id"
    [[ $body == *'"online":true'* ]] && return 0
    sleep 1
  done
  fail "the gateway is not online on the controller: $status $body"
}

# 1.
shellcheck -x ./*.sh netaccess-backup /opt/test/check.sh || fail "shellcheck"
pass "shellcheck: nothing in the scripts"

# 2.
out=$(./install-controller.sh --tls acme --host 192.0.2.10 2>&1) && fail "acme with an IP address was accepted: $out"
[[ $out == *"with --tls acme use domain names"* ]] || fail "acme with an IP address: $out"
[[ ! -e $ctrl_conf ]] || fail "a refused install wrote $ctrl_conf"
pass "install-controller.sh refuses acme with an IP address before it changes anything"

run_install ./install-controller.sh --tls acme --host ctrl.example.com --email admin@example.com
has $ctrl_conf '"tls": "acme"' '"hosts": ["ctrl.example.com"]' '"acme_email": "admin@example.com"' ||
  fail "controller.json: $(cat $ctrl_conf)"
[[ $(stat -c '%a %U %G' $ctrl_conf) == "640 root $ctrl_user" ]] || fail "controller.json: $(stat -c '%a %U %G' $ctrl_conf)"
[[ $(stat -c '%a %U' $ctrl_data) == "700 $ctrl_user" ]] || fail "$ctrl_data: $(stat -c '%a %U' $ctrl_data)"
systemctl is-active -q netaccess-controller postgresql netaccess-backup.timer || fail "a service is not active"
systemctl is-enabled -q netaccess-controller netaccess-backup.timer || fail "a service is not enabled"
[[ $(main_user netaccess-controller) == "$ctrl_user" ]] || fail "the controller runs as $(main_user netaccess-controller)"
[[ -n $(ss -Hltn 'sport = :443') ]] || fail "nothing listens on port 443"
[[ $(runuser -u postgres -- psql -XAtqc "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = 'netaccess'") == "$ctrl_user" ]] ||
  fail "the netaccess database does not belong to $ctrl_user"
migrations=$(sql "SELECT count(*) FROM schema_migrations")
((migrations > 0)) || fail "no migrations applied"
out=$(get_pin 2>&1) && fail "pin answered in acme mode: $out"
pass "cloud mode: Postgres, database of $ctrl_user with $migrations migrations, config 640, data 700, the controller on 443 as $ctrl_user"

# The local mode of the all-in-one install makes a new config and TLS key.
systemctl stop netaccess-controller
rm -r $ctrl_conf $ctrl_data

# 3.
ip link add lan0 type dummy
ip link set lan0 up
out=$(./install-all-in-one.sh --wan eth0 --lan nope0 2>&1) && fail "an interface that does not exist was accepted: $out"
[[ $out == *"there is no interface nope0"* ]] || fail "install with no interface nope0: $out"
if [[ -e $gw_conf ]] || dpkg -s dnsmasq-base >/dev/null 2>&1; then
  fail "the install with a wrong interface changed something"
fi
pass "install-gateway.sh refuses an interface that does not exist before it installs anything"

# A process named sshd-session stands for an SSH login. "exit" keeps bash
# from replacing itself with the script.
cp /bin/bash /root/sshd-session
out=$(/root/sshd-session -c './install-all-in-one.sh --wan eth0 --lan lan0; exit $?' 2>&1) &&
  fail "the gateway was installed from an SSH session without --wan-ssh: $out"
[[ $out == *"you are connected over SSH"* ]] || fail "install from an SSH session: $out"
[[ ! -e $gw_conf && ! -e /usr/local/bin/netaccess-gateway ]] || fail "the refused install changed something"
pass "from an SSH session without --wan-ssh, the install stops before it changes anything"

run_install ./install-all-in-one.sh --wan eth0 --lan lan0
has $gw_conf '"wan_interface": "eth0"' '"lan_interface": "lan0"' '"wan_ssh": false' || fail "gateway.json: $(cat $gw_conf)"
has $ctrl_conf '"tls": "self"' '"hosts": ["127.0.0.1"]' || fail "controller.json: $(cat $ctrl_conf)"
systemctl is-active -q netaccess-gateway netaccess-controller postgresql || fail "a service is not active"
systemctl is-enabled -q netaccess-gateway netaccess-controller || fail "a service is not enabled"
[[ $(stat -c '%a %U' $gw_data) == "750 root" ]] || fail "$gw_data: $(stat -c '%a %U' $gw_data)"
[[ $(stat -c '%a %U' $ctrl_data/tls.key) == "600 $ctrl_user" ]] || fail "tls.key: $(stat -c '%a %U' $ctrl_data/tls.key)"
nft list table inet netaccess >/dev/null || fail "the gateway's nftables table is missing"
[[ $(curl -sk -o /dev/null -w '%{http_code}' https://127.0.0.1/healthz) == 200 ]] || fail "/healthz"
[[ $(sql "SELECT count(*) FROM schema_migrations") == "$migrations" ]] || fail "the migrations changed"
pass "all-in-one: gateway and controller run, /healthz answers through the gateway's firewall, the database stays"

# 4.
printf 'correct horse battery\n' |
  runuser -u "$ctrl_user" -- netaccess-controller admin create -org "WiFi Test" -email admin@example.com >/dev/null ||
  fail "admin create"
login
api POST /v1/sites '{"name": "Sit test"}'
[[ $status == 201 ]] || fail "create site: $status $body"
site_id=$(field id)
api POST "/v1/sites/$site_id/gateways" '{"name": "Gateway test"}'
[[ $status == 201 ]] || fail "add gateway: $status $body"
gw_id=$(field id)
command=$(field adopt_command)
pin=$(get_pin)
[[ $command == "sudo netaccess-gateway adopt -controller https://127.0.0.1 -code "*" -pin $pin" ]] ||
  fail "adopt command: $command"
# There is no sudo in the container, and the test runs as root.
read -ra words <<<"${command#sudo }"
"${words[@]}" >/dev/null || fail "$command"
systemctl restart netaccess-gateway
wait_online
pass "the gateway adopts https://127.0.0.1 with pin $pin and comes online"

# 5.
sums=$(sha256sum $gw_conf $ctrl_conf $ctrl_data/tls.key)
run_install ./install-all-in-one.sh
[[ $(sha256sum $gw_conf $ctrl_conf $ctrl_data/tls.key) == "$sums" ]] || fail "a second run changed a config or the TLS key"
[[ $(get_pin) == "$pin" ]] || fail "the pin changed"
wait_online
pass "a second run keeps the configs and the pin, and the gateway comes back online"

# 6.
systemctl start netaccess-backup.service || fail "netaccess-backup.service"
[[ $(stat -c %a /var/backups/netaccess) == 700 ]] || fail "/var/backups/netaccess is not 700"
b=$(find /var/backups/netaccess -mindepth 1 -maxdepth 1 -name '20*' -type d)
[[ -n $b && $(wc -l <<<"$b") == 1 ]] || fail "backups: '$b'"
for f in netaccess.pgdump controller-data.tar.gz gateway.db etc-netaccess.tar.gz; do
  [[ -s $b/$f ]] || fail "$b/$f is missing"
done
pg_restore -l "$b/netaccess.pgdump" | grep -q 'TABLE DATA public gateways' || fail "the dump has no gateways"
tar -tzf "$b/controller-data.tar.gz" | grep -qx "${ctrl_data#/}/tls.key" || fail "controller-data.tar.gz has no tls.key"
[[ $(sqlite3 "$b/gateway.db" 'PRAGMA integrity_check') == ok ]] || fail "the gateway.db copy is damaged"
pass "netaccess-backup: $(cd "$b" && echo *) in $b"

# Everything is lost, then restored as docs/enstalasyon.md says.
systemctl stop netaccess-controller netaccess-gateway
runuser -u postgres -- dropdb netaccess
rm -r $ctrl_data /etc/netaccess
rm -f $gw_data/gateway.db*

tar -C / -xzf "$b/etc-netaccess.tar.gz"
tar -C / -xzf "$b/controller-data.tar.gz"
runuser -u postgres -- createdb -O "$ctrl_user" netaccess
runuser -u postgres -- pg_restore --exit-on-error -d netaccess <"$b/netaccess.pgdump" || fail "pg_restore"
install -m 600 "$b/gateway.db" $gw_data/gateway.db
systemctl start netaccess-controller netaccess-gateway

[[ $(sha256sum $gw_conf $ctrl_conf $ctrl_data/tls.key) == "$sums" ]] || fail "the restored configs or TLS key differ"
[[ $(stat -c '%a %U %G' $ctrl_conf) == "640 root $ctrl_user" ]] || fail "restored controller.json: $(stat -c '%a %U %G' $ctrl_conf)"
[[ $(get_pin) == "$pin" ]] || fail "the pin changed after the restore"
rm -f /root/jar
login
wait_online
netaccess-gateway tickets list >/dev/null || fail "tickets list on the restored gateway.db"
pass "restore: same configs and pin, the owner logs in, the gateway is still adopted and online"
