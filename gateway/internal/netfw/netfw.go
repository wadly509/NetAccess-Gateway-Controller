// Package netfw controls client access and bandwidth with nftables and tc.
package netfw

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"text/template"

	"netaccess/gateway/internal/config"
)

// Usage is the traffic counted for one client, in bytes.
type Usage struct {
	Up, Down uint64
}

// Firewall applies the gateway ruleset and per-client access and rate limits.
type Firewall struct {
	wan, lan       string
	lanAddress     netip.Prefix
	blockTethering bool
	wanSSH         bool
}

func New(cfg *config.Config) *Firewall {
	return &Firewall{
		wan:            cfg.WANInterface,
		lan:            cfg.LANInterface,
		lanAddress:     cfg.LANPrefix,
		blockTethering: cfg.BlockTethering,
		wanSSH:         cfg.WANSSH,
	}
}

// The first two lines make loading the ruleset atomic and repeatable: they
// create the table if missing, then delete it, before defining it again.
var ruleset = template.Must(template.New("ruleset").Parse(`table inet netaccess
delete table inet netaccess
table inet netaccess {
	# Clients are matched on IP and MAC together, so another device cannot take over an allowed IP.
	set authorized {
		type ipv4_addr . ether_addr
	}
	set authorized_ip {
		type ipv4_addr
	}
	# Per-client byte counters, read by Usage.
	set usage_up {
		type ipv4_addr
		size 65535
		flags dynamic
		counter
	}
	set usage_down {
		type ipv4_addr
		size 65535
		flags dynamic
		counter
	}
	# Client IP -> tc class. HTB picks the class from skb->priority, so no tc filters are needed.
	map client_class {
		type ipv4_addr : classid
	}
	# Per-client rate of queries to the captive resolver.
	set dns_limit {
		type ipv4_addr
		size 65535
		flags dynamic,timeout
		timeout 1m
	}
	# Addresses of walled garden domains, added by the captive resolver
	# (dnsmasq nftset) when it resolves them. They expire, so an address a
	# domain no longer uses does not stay open.
	set walled_garden {
		type ipv4_addr
		flags timeout
		timeout 1h
	}

	chain prerouting {
		type nat hook prerouting priority dstnat; policy accept;
		# DNS goes to our resolvers even when the client set its own server:
		# the normal one for logged-in clients, the captive one for the others.
		iifname "{{.LAN}}" ip saddr . ether saddr @authorized meta l4proto { tcp, udp } th dport 53 redirect to :53
		iifname "{{.LAN}}" ip saddr . ether saddr @authorized return
		iifname "{{.LAN}}" meta l4proto { tcp, udp } th dport 53 redirect to :{{.CaptiveDNS}}
		iifname "{{.LAN}}" ip daddr @walled_garden tcp dport 80 return
		# The captive resolver already points every name at the portal; this
		# catches clients that connect to an IP directly. The portal answers
		# the OS connectivity checks with a redirect, which makes phones open it.
		iifname "{{.LAN}}" tcp dport 80 redirect to :80
	}

	# Everything except the LAN and loopback, including the WAN, only gets
	# replies to the gateway's own connections.
	chain input {
		type filter hook input priority filter; policy drop;
		iifname "lo" accept
		iifname "{{.LAN}}" jump input_lan
		ct state established,related accept
{{- if .WANSSH}}
		iifname "{{.WAN}}" tcp dport 22 accept
{{- end}}
	}

	chain input_lan {
		# Before the conntrack rule, so a flood on one flow is limited too.
		meta l4proto { tcp, udp } th dport {{.CaptiveDNS}} update @dns_limit { ip saddr limit rate over 10/second burst 50 packets } drop
		ct state established,related accept
		meta l4proto { tcp, udp } th dport { 53, {{.CaptiveDNS}} } accept
		udp dport 67 accept
		tcp dport 80 accept
		icmp type echo-request accept
		# Refuse instead of dropping: before login every name resolves to the
		# gateway, and HTTPS checks must fail at once for phones to show the portal.
		meta l4proto tcp reject with tcp reset
		reject with icmpx admin-prohibited
	}

	chain forward {
		type filter hook forward priority filter; policy drop;
		# Clients may not reach private networks behind the WAN, such as the
		# upstream router or other customers behind a carrier-grade NAT.
		iifname "{{.LAN}}" oifname "{{.WAN}}" ip daddr { 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10 } reject with icmpx admin-prohibited
		iifname "{{.LAN}}" oifname "{{.WAN}}" ip saddr . ether saddr @authorized jump from_client
		iifname "{{.WAN}}" oifname "{{.LAN}}" ip daddr @authorized_ip ct state established,related jump to_client
		# Before login, only the walled garden is reachable, over HTTP and HTTPS.
		iifname "{{.LAN}}" oifname "{{.WAN}}" ip daddr @walled_garden tcp dport { 80, 443 } accept
		iifname "{{.WAN}}" oifname "{{.LAN}}" ip saddr @walled_garden tcp sport { 80, 443 } ct state established,related accept
		# Refuse quickly instead of dropping, so devices detect the portal without waiting for timeouts.
		iifname "{{.LAN}}" tcp dport 443 reject with tcp reset
		iifname "{{.LAN}}" reject with icmpx admin-prohibited
	}

	chain from_client {
{{- template "from_client" .}}
	}

	chain to_client {
		update @usage_down { ip daddr }
		meta priority set ip daddr map @client_class
		accept
	}

	chain postrouting {
		type nat hook postrouting priority srcnat; policy accept;
		oifname "{{.WAN}}" masquerade
	}
}
{{define "from_client"}}
{{- if .BlockTethering}}
		# A device sends with TTL 64 or 128, which is 63 or 127 here after forwarding.
		# Anything lower went through another router first, such as a phone hotspot.
		ip ttl != { 63, 127 } drop
{{- end}}
		update @usage_up { ip saddr }
		meta priority set ip saddr map @client_class
		accept
{{- end}}`))

// tethering replaces the rules of the from_client chain, and nothing else, in
// one transaction: the sets of allowed clients and their counters stay.
var tethering = template.Must(ruleset.New("tethering").Parse(`flush chain inet netaccess from_client
table inet netaccess {
	chain from_client {
{{- template "from_client" .}}
	}
}
`))

func (f *Firewall) render(t *template.Template) string {
	var b strings.Builder
	t.Execute(&b, struct {
		LAN, WAN       string
		CaptiveDNS     int
		BlockTethering bool
		WANSSH         bool
	}{f.lan, f.wan, config.CaptiveDNSPort, f.blockTethering, f.wanSSH})
	return b.String()
}

func (f *Firewall) renderRuleset() string { return f.render(ruleset) }

// SetBlockTethering turns the block of shared connections on or off without
// touching the clients allowed: their sessions and connections go on.
func (f *Firewall) SetBlockTethering(block bool) error {
	g := *f
	g.blockTethering = block
	if err := runInput(g.render(tethering), "nft", "-f", "-"); err != nil {
		return err
	}
	f.blockTethering = block
	return nil
}

// FlushWalledGarden forgets the addresses of the walled garden, so that a
// domain taken out of it stops working at once. Those of the domains still
// in it come back when a client resolves them again.
func (f *Firewall) FlushWalledGarden() error {
	return run("nft", "flush", "set", "inet", "netaccess", "walled_garden")
}

// Setup enables forwarding, configures the LAN address and loads a fresh
// ruleset with no clients allowed. Downloads are shaped on the LAN interface
// and uploads on the WAN interface.
func (f *Firewall) Setup() error {
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0); err != nil {
		return fmt.Errorf("enable IP forwarding: %w", err)
	}
	if err := run("ip", "link", "set", f.lan, "up"); err != nil {
		return err
	}
	if err := run("ip", "addr", "replace", f.lanAddress.String(), "dev", f.lan); err != nil {
		return err
	}
	if err := runInput(f.renderRuleset(), "nft", "-f", "-"); err != nil {
		return err
	}
	for _, dev := range []string{f.lan, f.wan} {
		_ = run("tc", "qdisc", "del", "dev", dev, "root") // fails when only the default qdisc exists
		if err := run("tc", "qdisc", "add", "dev", dev, "root", "handle", "1:", "htb"); err != nil {
			return err
		}
	}
	return nil
}

// Allow gives a client internet access at the given rates (0 means unlimited)
// and starts its byte counters from zero.
func (f *Firewall) Allow(ip netip.Addr, mac net.HardwareAddr, downKbps, upKbps int) error {
	class := classID(ip)
	var b strings.Builder
	fmt.Fprintf(&b, "add element inet netaccess authorized { %s . %s }\n", ip, mac)
	fmt.Fprintf(&b, "add element inet netaccess authorized_ip { %s }\n", ip)
	for _, set := range []string{"usage_up", "usage_down", "client_class"} {
		fmt.Fprintf(&b, "destroy element inet netaccess %s { %s }\n", set, ip)
	}
	fmt.Fprintf(&b, "add element inet netaccess usage_up { %s }\n", ip)
	fmt.Fprintf(&b, "add element inet netaccess usage_down { %s }\n", ip)
	if downKbps > 0 || upKbps > 0 {
		fmt.Fprintf(&b, "add element inet netaccess client_class { %s : %s }\n", ip, class)
	}
	if err := runInput(b.String(), "nft", "-f", "-"); err != nil {
		return err
	}
	if err := shape(f.lan, class, downKbps); err != nil {
		return err
	}
	return shape(f.wan, class, upKbps)
}

// shape gives the client's traffic leaving dev its own HTB class.
func shape(dev, class string, kbps int) error {
	if kbps <= 0 {
		return nil
	}
	rate := fmt.Sprintf("%dkbit", kbps)
	if err := run("tc", "class", "replace", "dev", dev, "parent", "1:", "classid", class, "htb", "rate", rate, "ceil", rate); err != nil {
		return err
	}
	return run("tc", "qdisc", "replace", "dev", dev, "parent", class, "fq_codel")
}

// Revoke removes a client's access, counters and rate limits.
func (f *Firewall) Revoke(ip netip.Addr, mac net.HardwareAddr) error {
	script := fmt.Sprintf(`destroy element inet netaccess authorized { %[1]s . %[2]s }
destroy element inet netaccess authorized_ip { %[1]s }
destroy element inet netaccess usage_up { %[1]s }
destroy element inet netaccess usage_down { %[1]s }
destroy element inet netaccess client_class { %[1]s }
`, ip, mac)
	if err := runInput(script, "nft", "-f", "-"); err != nil {
		return err
	}
	for _, dev := range []string{f.lan, f.wan} {
		_ = run("tc", "class", "del", "dev", dev, "classid", classID(ip)) // only exists if the ticket had a limit
	}
	return nil
}

// Usage returns the bytes counted for each allowed client since it was allowed.
func (f *Firewall) Usage() (map[netip.Addr]Usage, error) {
	up, err := readCounters("usage_up")
	if err != nil {
		return nil, err
	}
	down, err := readCounters("usage_down")
	if err != nil {
		return nil, err
	}
	usage := map[netip.Addr]Usage{}
	for ip, n := range up {
		u := usage[ip]
		u.Up = n
		usage[ip] = u
	}
	for ip, n := range down {
		u := usage[ip]
		u.Down = n
		usage[ip] = u
	}
	return usage, nil
}

func readCounters(set string) (map[netip.Addr]uint64, error) {
	out, err := exec.Command("nft", "-j", "list", "set", "inet", "netaccess", set).Output()
	if err != nil {
		return nil, fmt.Errorf("nft list set %s: %w", set, err)
	}
	return parseCounters(out)
}

// parseCounters reads the per-element counters from `nft -j list set` output.
func parseCounters(data []byte) (map[netip.Addr]uint64, error) {
	var doc struct {
		Nftables []struct {
			Set *struct {
				Elem []json.RawMessage `json:"elem"`
			} `json:"set"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	counts := map[netip.Addr]uint64{}
	for _, item := range doc.Nftables {
		if item.Set == nil {
			continue
		}
		for _, raw := range item.Set.Elem {
			var e struct {
				Elem struct {
					Val     string `json:"val"`
					Counter struct {
						Bytes uint64 `json:"bytes"`
					} `json:"counter"`
				} `json:"elem"`
			}
			// Elements without a counter are listed as plain strings; skip them.
			if json.Unmarshal(raw, &e) != nil {
				continue
			}
			if ip, err := netip.ParseAddr(e.Elem.Val); err == nil {
				counts[ip] = e.Elem.Counter.Bytes
			}
		}
	}
	return counts, nil
}

// classID numbers a client's tc class from the low 16 bits of its IP. Config
// requires a LAN of /16 or longer, so the numbers are unique.
func classID(ip netip.Addr) string {
	b := ip.As4()
	return fmt.Sprintf("1:%x", uint16(b[2])<<8|uint16(b[3]))
}

// LookupMAC finds a LAN client's MAC address in the kernel ARP table.
func LookupMAC(ip netip.Addr) (net.HardwareAddr, error) {
	f, err := os.Open("/proc/net/arp")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseARP(f, ip)
}

func parseARP(r io.Reader, ip netip.Addr) (net.HardwareAddr, error) {
	sc := bufio.NewScanner(r)
	sc.Scan() // header: IP address, HW type, Flags, HW address, Mask, Device
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) >= 4 && f[0] == ip.String() && f[2] != "0x0" { // flags 0x0: incomplete entry
			return net.ParseMAC(f[3])
		}
	}
	return nil, fmt.Errorf("no ARP entry for %s", ip)
}

func run(name string, args ...string) error {
	return runInput("", name, args...)
}

func runInput(input, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin = strings.NewReader(input)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, bytes.TrimSpace(out))
	}
	return nil
}
