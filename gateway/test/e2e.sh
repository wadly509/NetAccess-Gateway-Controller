#!/usr/bin/env bash
# End-to-end test of the gateway in one privileged container, with three
# network namespaces:
#   upstream  the ISP router (192.168.100.1). It owns the container's eth0,
#             which has internet, and NATs the gateway's traffic.
#   default   the gateway: WAN wan0 (192.168.100.2), LAN lan0 (10.10.0.1).
#   client    a device on the LAN.
# Needs internet access. Run with `make e2e`.
set -euo pipefail

pass() { echo "PASS: $*"; }
fail() { echo "FAIL: $*"; echo "--- gateway log ---"; cat /tmp/gateway.log; exit 1; }
client() { ip netns exec client "$@"; }
upstream() { ip netns exec upstream "$@"; }
# probe prints "<status> <redirect URL>" for a URL fetched by the client.
probe() { client curl -s -o /dev/null -m 10 -w '%{http_code} %{redirect_url}' "$1" || true; }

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
upstream ip route add 10.10.0.0/24 via 192.168.100.2 # lets test (4) aim at the LAN address
upstream nc -lk 192.168.100.1 8080 >/dev/null 2>&1 & # a service on the router, for test (3)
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

# (4) The WAN only gets replies to the gateway's own connections.
upstream curl -s -m 3 -o /dev/null http://10.10.0.1/ && fail "(4) the portal answers from the WAN"
upstream dig +tries=1 +timeout=2 @10.10.0.1 example.com >/dev/null && fail "(4) DNS answers from the WAN"
pass "(4) from the WAN, 10.10.0.1:80 and :53 do not answer"

# DNS before login: the captive resolver answers, even when asked through 8.8.8.8.
answer=$(client dig +noall +answer @8.8.8.8 example.com A)
read -r _ ttl _ _ ip <<<"$answer" || true # "example.com. 1 IN A 10.10.0.1"
[[ $ip == 10.10.0.1 && $ttl -le 1 ]] || fail "(a) example.com before login: '$answer'"
pass "(a) example.com resolves to the portal 10.10.0.1 (TTL $ttl), even through 8.8.8.8"

# Watch the WAN to see which queries reach the upstream servers.
tcpdump -i wan0 -n -l port 53 >/tmp/wan-dns.txt 2>/dev/null &
tcpdump_pid=$!
sleep 1
garden=$(client dig +short www.wikipedia.org A | grep -E '^[0-9.]+$' | head -1 || true)
[[ -n $garden && $garden != 10.10.0.1 ]] || fail "(b) walled garden www.wikipedia.org: '$garden'"
pass "(b) walled garden www.wikipedia.org resolves to its real address $garden"

label="tunnel$RANDOM$RANDOM"
client dig @10.10.0.1 "$label.example.com" TXT | grep -q "status: NOERROR" || fail "(c) no answer to the TXT query"
sleep 1
kill "$tcpdump_pid"; wait "$tcpdump_pid" 2>/dev/null || true
grep -q wikipedia /tmp/wan-dns.txt || fail "(c) the WAN capture did not see the walled garden query"
grep -q "$label" /tmp/wan-dns.txt && fail "(c) the TXT query for $label.example.com reached the upstream servers"
pass "(c) the TXT query for $label.example.com was answered locally and never left through the WAN"

# (1) Before login the walled garden opens over HTTP and HTTPS; nothing else does.
client curl -s -m 10 -o /dev/null https://www.wikipedia.org || fail "(1) https://www.wikipedia.org before login"
nft list set inet netaccess walled_garden | grep -q "$garden expires" || fail "(1) $garden is not in the walled_garden set with an expiry: $(nft list set inet netaccess walled_garden)"
got=$(probe http://www.wikipedia.org/)
[[ $got != "302 http://10.10.0.1/" && $got != 000* ]] || fail "(1) http://www.wikipedia.org before login: '$got'"
example_ip=$(dig +short @1.1.1.1 example.com A | grep -E '^[0-9.]+$' | head -1 || true)
[[ -n $example_ip ]] || fail "(1) could not look up example.com's real address"
client curl -s -m 5 -o /dev/null https://example.com && fail "(1) https://example.com works before login"
client curl -s -m 5 -o /dev/null --resolve "example.com:443:$example_ip" https://example.com && fail "(1) example.com's real address $example_ip is reachable before login"
pass "(1) www.wikipedia.org opens before login (HTTPS, and HTTP gets '$got'), and $garden expires from the walled garden set; example.com stays refused, by name and at $example_ip"

# Before login
for url in http://connectivitycheck.gstatic.com/generate_204 \
           http://captive.apple.com/hotspot-detect.html \
           http://www.msftconnecttest.com/connecttest.txt; do
  got=$(probe "$url")
  [[ $got == "302 http://10.10.0.1/" ]] || fail "$url before login: '$got'"
done
pass "Android, Apple and Windows checks are redirected to the portal"
start=$(date +%s%N)
client curl -s -m 5 -o /dev/null https://example.com && fail "HTTPS works before login"
elapsed_ms=$(( ($(date +%s%N) - start) / 1000000 ))
(( elapsed_ms < 2000 )) || fail "HTTPS before login took $elapsed_ms ms to fail; it should be refused at once"
pass "HTTPS is refused at once before login ($elapsed_ms ms)"

# (d) 200 queries sent at once over one UDP socket. The limit is 10/s per
# client after a burst of 50, so most must be dropped.
sleep 6 # let the earlier queries' tokens refill
cat >/tmp/burst.sh <<'EOF'
exec 3<>/dev/udp/10.10.0.1/53
for _ in {1..200}; do
  # Query for xburstx.example.com, type A
  printf '\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07xburstx\x07example\x03com\x00\x00\x01\x00\x01' >&3
done
# Each answer repeats the question once.
timeout 2 cat <&3 | grep -ao xburstx | wc -l
EOF
answered=$(client bash /tmp/burst.sh)
(( answered > 0 && answered <= 100 )) || fail "(d) $answered of 200 queries in a burst were answered"
pass "(d) burst of 200 queries: $answered answered, $((200 - answered)) dropped"
sleep 6
client dig +short +tries=1 +timeout=2 @10.10.0.1 example.com | grep -qx 10.10.0.1 || fail "(d) DNS did not recover after the burst"
pass "(d) DNS answers again once the burst is over"

# (2) At most 5 wrong codes per minute per IP. This runs from a second address
# on the client, so the main address can log in below; the end of the test
# checks that the block lifts after a minute.
client ip addr add 10.10.0.50/24 dev eth0
try_login() { client curl -s --interface 10.10.0.50 -d "code=$1" http://10.10.0.1/login; }
code2=$(netaccess-gateway tickets create -minutes 5)
for i in {1..5}; do
  try_login WRONG234 | grep -q "pa bon" || fail "(2) wrong code $i was not refused normally"
done
try_login WRONG234 | grep -q "Twòp kòd" || fail "(2) the 6th wrong code was not blocked"
try_login "$code2" | grep -q "Twòp kòd" || fail "(2) a good code was accepted during the block"
blocked_at=$(date +%s)
pass "(2) the 6th wrong code within a minute is blocked, and so is a good code"

# Login
code=$(netaccess-gateway tickets create -minutes 1 -down 1000 -up 500)
client curl -s -d "code=WRONG234" http://10.10.0.1/login | grep -q "pa bon" || fail "wrong code accepted"
got=$(client curl -s -o /dev/null -w '%{http_code}' -d "code=${code,,}" http://10.10.0.1/login)
[[ $got == 303 ]] || fail "login returned $got"
login_at=$(date +%s)
client curl -s http://10.10.0.1/ | grep -q "Ou konekte" || fail "status page does not show the session"
pass "login with ticket $code (typed in lower case)"

real=$(client dig +short example.com A | grep -E '^[0-9.]+$' | head -1 || true)
[[ -n $real && $real != 10.10.0.1 ]] || fail "(e) example.com after login: '$real'"
pass "(e) after login example.com resolves to its real address $real"

got=$(probe http://connectivitycheck.gstatic.com/generate_204)
[[ $got == "204 " ]] || fail "Android check after login: '$got'"
client curl -s -m 10 -o /dev/null https://example.com || fail "HTTPS after login"
pass "internet works after login"

# (3) Logged-in clients still cannot reach private networks behind the WAN.
timeout 3 bash -c '</dev/tcp/192.168.100.1/8080' || fail "(3) the test service on the upstream router is down"
client timeout 3 bash -c '</dev/tcp/192.168.100.1/8080' 2>/dev/null && fail "(3) the client reached 192.168.100.1:8080"
client ping -c1 -W2 192.168.100.1 >/dev/null && fail "(3) the client can ping the upstream router"
pass "(3) after login the upstream router 192.168.100.1 is unreachable (ping and TCP), while the internet works"

# A device sends with TTL 64; 63 means the packet went through another router first.
client sh -c 'echo 63 > /proc/sys/net/ipv4/ip_default_ttl'
client curl -s -m 5 -o /dev/null https://example.com && fail "traffic with TTL 63 (shared connection) not blocked"
client sh -c 'echo 64 > /proc/sys/net/ipv4/ip_default_ttl'
client curl -s -m 10 -o /dev/null https://example.com || fail "HTTPS with TTL 64 after the TTL test"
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

# (2) A minute after the block, the good code works.
wait_for=$(( blocked_at + 61 - $(date +%s) ))
(( wait_for > 0 )) && sleep "$wait_for"
got=$(client curl -s -o /dev/null -w '%{http_code}' --interface 10.10.0.50 -d "code=$code2" http://10.10.0.1/login)
[[ $got == 303 ]] || fail "(2) good code a minute after the block returned $got"
pass "(2) a minute after the block, the good code logs in"

echo "ALL PASSED"
