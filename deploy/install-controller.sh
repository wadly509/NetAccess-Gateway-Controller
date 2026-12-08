#!/bin/bash
# Installs the NetAccess controller on Debian 13 (docs/enstalasyon.md):
# Postgres 17 and the netaccess database, the netaccess-controller system
# user, the binary, /etc/netaccess/controller.json, the systemd service and
# the daily backup. Run it again with a new binary to upgrade: the config,
# the database and the TLS key stay.
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=common.sh
. "$(dirname "$0")/common.sh"

usage="usage: $0 --tls self --host address [--host address]... [--listen :443]
       $0 --tls acme --host domain [--host domain]... [--email address] [--listen :443]

  --tls self  local mode: the controller makes its own certificate, which gateways pin
  --tls acme  cloud mode: certificates from Let's Encrypt, which must reach port 443
  --host      a name or IP address gateways use to reach the controller;
              the first one goes in the adoption command
  --email     contact address for Let's Encrypt (acme only)

The options make the config of a first install. After it, edit
/etc/netaccess/controller.json and run the script again."

user=netaccess-controller
conf=/etc/netaccess/controller.json
data_dir=/var/lib/netaccess-controller
tls='' email='' listen=:443 opts=0
hosts=()
while (($#)); do
  if [[ $1 == -h || $1 == --help ]]; then
    echo "$usage"
    exit 0
  fi
  (($# >= 2)) || die "$1 needs a value"$'\n'"$usage"
  case $1 in
    --tls) tls=$2 ;;
    --host) hosts+=("$2") ;;
    --email) email=$2 ;;
    --listen) listen=$2 ;;
    *) die "unknown option $1"$'\n'"$usage" ;;
  esac
  opts=1
  shift 2
done

# check_options validates the options of a first install, before the script
# changes anything. The values go into JSON, so they are restricted to the
# characters of names, addresses and ports.
check_options() {
  [[ $tls == self || $tls == acme ]] || die "--tls self or --tls acme is required"$'\n'"$usage"
  ((${#hosts[@]} > 0)) || die "--host is required: the address gateways use to reach the controller"$'\n'"$usage"
  local h
  for h in "${hosts[@]}"; do
    [[ $h =~ ^[A-Za-z0-9.:-]+$ ]] || die "--host $h is not a name or an IP address"
    # Let's Encrypt certifies domain names only.
    if [[ $tls == acme && ($h =~ ^[0-9.]+$ || $h == *:*) ]]; then
      die "--host $h is an IP address; with --tls acme use domain names"
    fi
  done
  local email_re='^[^"\[:space:]@]+@[^"\[:space:]@]+$'
  if [[ -n $email ]]; then
    [[ $tls == acme ]] || die "--email is for --tls acme only"
    [[ $email =~ $email_re ]] || die "--email $email is not an email address"
  fi
  [[ $listen =~ ^[A-Za-z0-9.:-]*:[0-9]+$ ]] || die "--listen $listen is not an address with a port, e.g. :443"
}

# write_config writes controller.json, readable by the controller's user. The
# database is the local Postgres, through its socket: Postgres trusts the
# system user of the same name (peer authentication), so there is no password.
write_config() {
  log "writing $conf"
  local list='' h email_line=''
  for h in "${hosts[@]}"; do
    list+="${list:+, }\"$h\""
  done
  [[ -z $email ]] || email_line=$'\n'"  \"acme_email\": \"$email\","
  install -d -m 755 /etc/netaccess
  cat >"$conf.tmp" <<EOF
{
  "listen": "$listen",
  "tls": "$tls",
  "hosts": [$list],$email_line
  "database_url": "postgres:///netaccess?host=/run/postgresql",
  "data_dir": "$data_dir"
}
EOF
  mv "$conf.tmp" "$conf"
}

psql_postgres() { runuser -u postgres -- psql -XAtqc "$1"; }

# setup_database starts Postgres and creates the netaccess role and database,
# once. The controller applies its migrations when it starts.
setup_database() {
  log "setting up the netaccess database"
  systemctl enable --now postgresql
  for _ in $(seq 30); do
    pg_isready -q && break
    sleep 1
  done
  pg_isready -q || die "Postgres does not answer; see journalctl -u postgresql@17-main"
  if [[ -z $(psql_postgres "SELECT 1 FROM pg_roles WHERE rolname = '$user'") ]]; then
    runuser -u postgres -- createuser "$user"
  fi
  if [[ -z $(psql_postgres "SELECT 1 FROM pg_database WHERE datname = 'netaccess'") ]]; then
    runuser -u postgres -- createdb -O "$user" netaccess
  fi
}

check_system
# The postgres user cannot read the directory sudo started in.
cd /
[[ -x $here/netaccess-controller ]] || die "$here/netaccess-controller is missing: run the script from the bundle of make -C deploy dist"
first=0
if [[ ! -f $conf ]]; then
  first=1
  check_options
elif ((opts)); then
  warn "$conf exists and stays as it is: the options only make the config of a first install"
fi

apt_install postgresql-17 ca-certificates curl rsync
if ! id -u "$user" >/dev/null 2>&1; then
  log "creating the system user $user"
  useradd --system --user-group --home-dir "$data_dir" --no-create-home --shell /usr/sbin/nologin "$user"
fi
# The data directory holds the TLS key (tls.key, mode 600).
install -d -m 700 -o "$user" -g "$user" "$data_dir"
setup_database
[[ -f $conf ]] || write_config
# Also for a config restored from a backup of another machine, where the
# group of the controller has another id.
chown "root:$user" "$conf"
chmod 640 "$conf"

log "installing /usr/local/bin/netaccess-controller"
install -m 755 "$here/netaccess-controller" /usr/local/bin/netaccess-controller
install -m 644 "$here/netaccess-controller.service" /etc/systemd/system/
systemctl daemon-reload
install_backup
start_service netaccess-controller

listen=$(json_string "$conf" listen)
port=${listen##*:}
if [[ $(json_string "$conf" tls) == self ]]; then
  for _ in $(seq 30); do
    curl -skf -o /dev/null "https://127.0.0.1:$port/healthz" && break
    sleep 1
  done
  curl -skf -o /dev/null "https://127.0.0.1:$port/healthz" || die "the controller does not answer on https://127.0.0.1:$port/healthz"
  log "the controller answers on port $port; its pin is $(runuser -u "$user" -- netaccess-controller pin)"
else
  log "the controller runs on port $port; it gets its Let's Encrypt certificate at the first connection to its domain"
fi
if ((first)); then
  cat <<EOF

Next: create the first owner (the password is asked twice):
  sudo -u $user netaccess-controller admin create -org "Organization name" -email you@example.com
EOF
fi
