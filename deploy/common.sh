# shellcheck shell=bash
# Functions shared by the install scripts, which source this file. It sits
# next to them in the bundle of `make -C deploy dist`, with the binaries,
# the systemd units and the example config.

# here is the bundle directory.
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

log() { printf '==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

# check_system stops unless the script runs as root on Debian 13, the only
# system the scripts know: it has Postgres 17, nftables 1.1 and kernel 6.12.
check_system() {
  [[ $EUID -eq 0 ]] || die "run this script as root: sudo $0"
  local codename
  codename=$(sed -n 's/^VERSION_CODENAME=//p' /etc/os-release)
  [[ $codename == trixie ]] || die "this script is for Debian 13 (trixie); this system is '${codename:-unknown}'"
}

apt_install() {
  log "installing packages: $*"
  apt-get update -q
  DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends "$@"
}

# json_string FILE KEY prints the string value of KEY in a config file. The
# configs the scripts write keep one key per line.
json_string() {
  sed -nE 's/.*"'"$2"'"[[:space:]]*:[[:space:]]*"([^"]*)".*/\1/p' "$1" | head -n 1
}

# install_backup installs netaccess-backup and its daily timer. The backup
# saves whichever of the gateway and the controller the machine has.
install_backup() {
  log "installing the daily backup"
  install -m 755 "$here/netaccess-backup" /usr/local/sbin/netaccess-backup
  install -m 644 "$here/netaccess-backup.service" "$here/netaccess-backup.timer" /etc/systemd/system/
  systemctl daemon-reload
  systemctl enable --now netaccess-backup.timer
}

# start_service enables a unit, (re)starts it, and checks it is still running
# 5 seconds later without a restart: Restart=always hides a crash at start.
start_service() {
  local unit=$1
  log "starting $unit"
  systemctl enable "$unit"
  systemctl restart "$unit"
  sleep 5
  if [[ $(systemctl is-active "$unit") != active || $(systemctl show -p NRestarts --value "$unit") != 0 ]]; then
    journalctl -u "$unit" -n 20 --no-pager >&2 || true
    die "$unit does not stay running; see journalctl -u $unit"
  fi
}
