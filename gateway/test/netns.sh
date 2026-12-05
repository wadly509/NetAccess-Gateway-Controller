#!/usr/bin/env bash
# Network of the end-to-end tests, in one privileged container with three
# network namespaces:
#   upstream  the ISP router (192.168.100.1). It owns the container's eth0,
#             and NATs the gateway's traffic, like a router behind CGNAT.
#   default   the gateway: WAN wan0 (192.168.100.2), LAN lan0 (10.10.0.1).
#   client    a device on the LAN.
# It also writes /etc/netaccess/gateway.json. test/e2e.sh sources it, and the
# controller's end-to-end test runs it in the gateway's container.
set -euo pipefail

client() { ip netns exec client "$@"; }
upstream() { ip netns exec upstream "$@"; }

# WAN: the upstream namespace takes over eth0 and routes for the gateway.
ip netns add upstream
eth0_addr=$(ip -4 -o addr show eth0 | awk '{print $4}')
eth0_router=$(ip route | awk '/^default/ {print $3}')
ip link set eth0 netns upstream
upstream ip link set lo up
upstream ip addr add "$eth0_addr" dev eth0
upstream ip link set eth0 up
upstream ip route add default via "$eth0_router"
upstream sh -c 'echo 1 > /proc/sys/net/ipv4/ip_forward'
upstream nft -f - <<'EOF'
table ip upstream {
	chain postrouting {
		type nat hook postrouting priority srcnat;
		oifname "eth0" masquerade
	}
}
EOF
ip link add wan0 type veth peer name up0 netns upstream
upstream ip addr add 192.168.100.1/24 dev up0
upstream ip link set up0 up
upstream ip route add 10.10.0.0/24 via 192.168.100.2 # lets tests aim at the LAN address from the WAN
ip addr add 192.168.100.2/24 dev wan0
ip link set wan0 up
ip route add default via 192.168.100.1

# LAN: lan0 (gateway side) <-> eth0 in the client namespace.
ip netns add client
ip link add lan0 type veth peer name eth0 netns client
client ip link set lo up
client ip link set eth0 up
# `ip netns exec` mounts this over /etc/resolv.conf inside the namespace.
mkdir -p /etc/netns/client /etc/netaccess
touch /etc/netns/client/resolv.conf

cat > /etc/netaccess/gateway.json <<EOF
{
  "wan_interface": "wan0",
  "lan_interface": "lan0",
  "lan_address": "10.10.0.1/24",
  "dhcp_start": "10.10.0.100",
  "dhcp_end": "10.10.0.200",
  "walled_garden": ["wikipedia.org"],
  "block_tethering": true
}
EOF
