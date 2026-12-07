#!/bin/bash
# Installs the gateway and the controller on one machine, the all-in-one mode
# of docs/controller-konsepsyon.md (section 1.5): the controller in local mode
# ("tls": "self"), which the gateway beside it reaches at https://127.0.0.1.
# Run it again with new binaries to upgrade both.
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=common.sh
. "$(dirname "$0")/common.sh"

usage="usage: $0 --wan interface --lan interface [--wan-ssh]

The options are those of install-gateway.sh. The controller listens on port
443, which the gateway's firewall closes on the WAN and the LAN: reach it from
the machine itself, or through SSH (docs/enstalasyon.md)."

for arg in "$@"; do
  if [[ $arg == -h || $arg == --help ]]; then
    echo "$usage"
    exit 0
  fi
done
check_system

# The gateway first: its script stops before changing anything if starting
# the gateway would cut the SSH session.
"$here/install-gateway.sh" "$@"
if [[ -f /etc/netaccess/controller.json ]]; then
  "$here/install-controller.sh"
else
  "$here/install-controller.sh" --tls self --host 127.0.0.1
fi
cat <<EOF

The gateway adopts the controller with the command the controller gives when
you add a gateway, with -controller https://127.0.0.1: see docs/enstalasyon.md.
EOF
