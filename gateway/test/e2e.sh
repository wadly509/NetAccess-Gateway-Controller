#!/usr/bin/env bash
# End-to-end test of the gateway in one privileged container. The container's
# eth0 is the WAN; a "client" network namespace is plugged into the LAN side
# through a veth pair. Needs internet access. Run with `make e2e`.
set -euo pipefail

pass() { echo "PASS: $*"; }
fail() { echo "FAIL: $*"; echo "--- gateway log ---"; cat /tmp/gateway.log; exit 1; }
client() { ip netns exec client "$@"; }
# probe prints "<status> <redirect URL>" for a URL fetched by the client.
probe() { client curl -s -o /dev/null -m 10 -w '%{http_code} %{redirect_url}' "$1" || true; }

ip netns add client
ip link add lan0 type veth peer name eth0 netns client
client ip link set lo up
client ip link set eth0 up
# `ip netns exec` mounts this over /etc/resolv.conf inside the namespace.
mkdir -p /etc/netns/client /etc/netaccess
touch /etc/netns/client/resolv.conf

cat > /etc/netaccess/gateway.json <<EOF
{
  "wan_interface": "eth0",
  "lan_interface": "lan0",
  "lan_address": "10.10.0.1/24",
  "dhcp_start": "10.10.0.100",
  "dhcp_end": "10.10.0.200",
  "block_tethering": true
}
EOF
netaccess-gateway run >/tmp/gateway.log 2>&1 &
sleep 2

# DHCP and DNS
client dhcpcd -4 -1 -t 20 eth0 >/dev/null 2>&1 || fail "no DHCP lease"
client_ip=$(client ip -4 -o addr show eth0 | awk '{print $4}' | cut -d/ -f1)
[[ $client_ip == 10.10.0.* ]] || fail "client got address '$client_ip'"
# dhcpcd can exit before its route is installed.
for _ in {1..10}; do client ip route | grep -q "default via 10.10.0.1" && break; sleep 1; done
client ip route | grep -q "default via 10.10.0.1" || fail "no default route via the gateway"
grep -q "^nameserver 10.10.0.1$" /etc/netns/client/resolv.conf || fail "DHCP did not give the gateway as DNS server"
pass "DHCP gave $client_ip, router and DNS 10.10.0.1"

client getent hosts example.com >/dev/null || fail "DNS lookup failed"
# dnsmasq answers version.bind; a real 8.8.8.8 would not say "dnsmasq".
client dig +short @8.8.8.8 version.bind chaos txt | grep -q dnsmasq || fail "DNS to 8.8.8.8 was not redirected"
pass "DNS to an outside server is answered by the gateway"

# Before login
for url in http://connectivitycheck.gstatic.com/generate_204 \
           http://captive.apple.com/hotspot-detect.html \
           http://www.msftconnecttest.com/connecttest.txt; do
  got=$(probe "$url")
  [[ $got == "302 http://10.10.0.1/" ]] || fail "$url before login: '$got'"
done
pass "Android, Apple and Windows checks are redirected to the portal"
client curl -s -m 5 -o /dev/null https://example.com && fail "HTTPS works before login"
pass "HTTPS is refused before login"

# Login
code=$(netaccess-gateway tickets create -minutes 1 -down 1000 -up 500)
client curl -s -d "code=WRONG234" http://10.10.0.1/login | grep -q "pa bon" || fail "wrong code accepted"
got=$(client curl -s -o /dev/null -w '%{http_code}' -d "code=${code,,}" http://10.10.0.1/login)
[[ $got == 303 ]] || fail "login returned $got"
login_at=$(date +%s)
client curl -s http://10.10.0.1/ | grep -q "Ou konekte" || fail "status page does not show the session"
pass "login with ticket $code (typed in lower case)"

got=$(probe http://connectivitycheck.gstatic.com/generate_204)
[[ $got == "204 " ]] || fail "Android check after login: '$got'"
client curl -s -m 10 -o /dev/null https://example.com || fail "HTTPS after login"
pass "internet works after login"

wan_gateway=$(ip route | awk '/^default/ {print $3}')
client ping -c1 -W2 -t 64 "$wan_gateway" >/dev/null || fail "ping with TTL 64"
client ping -c1 -W2 -t 63 "$wan_gateway" >/dev/null && fail "TTL 63 (shared connection) not blocked"
pass "traffic from a shared connection (TTL 63) is blocked"

# Rate limit: 1000 kbit/s is 125 kB/s.
speed=$(client curl -s -o /dev/null -m 30 -w '%{speed_download}' 'https://speed.cloudflare.com/__down?bytes=1000000' || true)
speed=${speed%.*}
(( speed > 0 && speed < 160000 )) || fail "download at $speed B/s, limit is 125000"
class=$(printf '1:%x' "${client_ip##*.}")
shaped=$(tc -s class show dev lan0 | awk -v c="$class" '/^class htb/ {cls = $3} /Sent/ && cls == c {print $2}')
(( ${shaped:-0} > 1000000 )) || fail "download did not go through tc class $class (${shaped:-0} bytes)"
pass "download limited to $((speed / 1000)) kB/s by tc class $class"

# Usage is saved on the next accounting tick (every 10 s).
for waited in {1..30}; do
  sleep 1
  used=$(netaccess-gateway tickets list | awk -v c="$code" '$1 == c {print $6}')
  awk -v u="$used" 'BEGIN { exit !(u >= 0.9) }' && break
done
awk -v u="$used" 'BEGIN { exit !(u >= 0.9) }' || fail "ticket shows $used MB used, expected about 1"
pass "data counted: $used MB (saved after ${waited} s)"

# The 1-minute ticket expires; the next tick (every 10 s) ends the session.
wait_for=$(( login_at + 75 - $(date +%s) ))
(( wait_for > 0 )) && sleep "$wait_for"
got=$(probe http://connectivitycheck.gstatic.com/generate_204)
[[ $got == "302 http://10.10.0.1/" ]] || fail "Android check after expiry: '$got'"
client curl -s -d "code=$code" http://10.10.0.1/login | grep -q "ekspire" || fail "expired ticket accepted"
pass "access ends when the ticket expires"

echo "ALL PASSED"
