#!/bin/bash
# Installs the NetAccess gateway on Debian 13 (docs/enstalasyon.md): its
# packages, the binary, /etc/netaccess/gateway.json from the example, the
# systemd service and the daily backup. Run it again with a new binary to
# upgrade: the config and gateway.db stay.
#
# The gateway runs as root: it loads nftables rules, shapes traffic with tc
# and runs dnsmasq, which serves DHCP on raw sockets.
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=common.sh
. "$(dirname "$0")/common.sh"

usage="usage: $0 --wan interface --lan interface [--wan-ssh]

  --wan      the interface to the Internet
  --lan      the interface to the WiFi clients; the gateway gives it its address
  --wan-ssh  accept SSH on the WAN (\"wan_ssh\": true). Without it, the gateway
             blocks SSH as soon as it starts. It always blocks SSH on the LAN.

The options make the config of a first install. After it, edit
/etc/netaccess/gateway.json and run the script again."

conf=/etc/netaccess/gateway.json
wan='' lan='' wan_ssh=false opts=0
while (($#)); do
  case $1 in
    -h | --help)
      echo "$usage"
      exit 0
      ;;
    --wan-ssh)
      wan_ssh=true
      shift
      ;;
    --wan | --lan)
      (($# >= 2)) || die "$1 needs an interface name"
      if [[ $1 == --wan ]]; then wan=$2; else lan=$2; fi
      shift 2
      ;;
    *) die "unknown option $1"$'\n'"$usage" ;;
  esac
  opts=1
done

# under_ssh reports whether the script runs in an SSH session: one of its
# ancestors is sshd (sshd-session since OpenSSH 9.8).
under_ssh() {
  local pid=$$
  while ((pid > 1)); do
    [[ $(cat "/proc/$pid/comm" 2>/dev/null) == sshd* ]] && return 0
    pid=$(awk '/^PPid:/ { print $2 }' "/proc/$pid/status" 2>/dev/null) || return 1
    [[ -n $pid ]] || return 1
  done
  return 1
}

check_system

# Once it starts, the gateway drops SSH on the WAN unless "wan_ssh" is true.
# Stop before changing anything rather than cut the session running this.
if [[ $(systemctl is-active netaccess-gateway) != active ]] && under_ssh; then
  ssh_ok=$wan_ssh
  if [[ -f $conf ]]; then
    ssh_ok=false
    if grep -Eq '"wan_ssh"[[:space:]]*:[[:space:]]*true' "$conf"; then ssh_ok=true; fi
  fi
  [[ $ssh_ok == true ]] || die "you are connected over SSH, and the gateway blocks SSH as soon as it starts.
Run the script again with --wan-ssh (or set \"wan_ssh\": true in $conf if it exists):
SSH then works on the WAN, never on the LAN. Or run the script from the console."
fi

[[ -x $here/netaccess-gateway ]] || die "$here/netaccess-gateway is missing: run the script from the bundle of make -C deploy dist"
# The dnsmasq package runs its own service, which takes port 53.
# shellcheck disable=SC2016 # ${Status} is a dpkg-query field
if dpkg-query -W -f='${Status}' dnsmasq 2>/dev/null | grep -q 'ok installed'; then
  die "the dnsmasq package is installed, and its service takes port 53 from the gateway. Remove it (apt remove dnsmasq): the gateway needs dnsmasq-base only"
fi
if [[ ! -f $conf ]]; then
  [[ -n $wan && -n $lan ]] || die "--wan and --lan are required on a first install. The interfaces of this machine:"$'\n'"$(ip -br link)"
  [[ $wan != "$lan" ]] || die "the WAN and the LAN must be two interfaces"
  for i in "$wan" "$lan"; do
    if ! [[ $i =~ ^[A-Za-z0-9._-]+$ ]] || ! ip link show dev "$i" >/dev/null 2>&1; then
      die "there is no interface $i. The interfaces of this machine:"$'\n'"$(ip -br link)"
    fi
  done
elif ((opts)); then
  warn "$conf exists and stays as it is: the options only make the config of a first install"
fi

apt_install nftables iproute2 dnsmasq-base sqlite3 ca-certificates rsync
if [[ ! -f $conf ]]; then
  log "writing $conf"
  install -d -m 755 /etc/netaccess
  sed -E -e "s/(\"wan_interface\": *\")[^\"]*/\1$wan/" \
    -e "s/(\"lan_interface\": *\")[^\"]*/\1$lan/" \
    -e "s/(\"wan_ssh\": *)(true|false)/\1$wan_ssh/" \
    "$here/gateway.example.json" >"$conf.tmp"
  chmod 644 "$conf.tmp"
  mv "$conf.tmp" "$conf"
fi

log "installing /usr/local/bin/netaccess-gateway"
install -m 755 "$here/netaccess-gateway" /usr/local/bin/netaccess-gateway
# gateway.db, in the data directory, holds the controller token.
data_dir=$(json_string "$conf" data_dir)
install -d -m 750 "${data_dir:-/var/lib/netaccess}"
install -m 644 "$here/netaccess-gateway.service" /etc/systemd/system/
systemctl daemon-reload
install_backup
start_service netaccess-gateway
log "the gateway runs: LAN $(json_string "$conf" lan_address) on $(json_string "$conf" lan_interface)"
