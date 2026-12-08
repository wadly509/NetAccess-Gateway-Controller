package netfw

import (
	"net/netip"
	"strings"
	"testing"
)

func TestParseCounters(t *testing.T) {
	// Output of `nft -j list set` (nftables 1.1.3), plus a plain element without a counter.
	out := `{"nftables": [{"metainfo": {"version": "1.1.3", "json_schema_version": 1}},
	{"set": {"family": "inet", "name": "usage_up", "table": "netaccess", "type": "ipv4_addr", "flags": ["dynamic"],
	"elem": [{"elem": {"val": "10.10.0.100", "counter": {"packets": 3, "bytes": 1500}}}, "10.10.0.101"]}}]}`
	counts, err := parseCounters([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 1 || counts[netip.MustParseAddr("10.10.0.100")] != 1500 {
		t.Fatalf("counts = %v, want 10.10.0.100: 1500", counts)
	}
}

func TestParseARP(t *testing.T) {
	arp := `IP address       HW type     Flags       HW address            Mask     Device
10.10.0.100      0x1         0x2         02:00:00:00:00:0a     *        lan0
10.10.0.101      0x1         0x0         00:00:00:00:00:00     *        lan0
`
	mac, err := parseARP(strings.NewReader(arp), netip.MustParseAddr("10.10.0.100"))
	if err != nil || mac.String() != "02:00:00:00:00:0a" {
		t.Fatalf("parseARP = %v, %v", mac, err)
	}
	if _, err := parseARP(strings.NewReader(arp), netip.MustParseAddr("10.10.0.101")); err == nil {
		t.Fatal("incomplete ARP entry returned a MAC")
	}
}

func TestClassID(t *testing.T) {
	if got := classID(netip.MustParseAddr("10.10.1.100")); got != "1:164" {
		t.Fatalf("classID = %s, want 1:164", got)
	}
}

func TestRulesetTethering(t *testing.T) {
	f := &Firewall{wan: "wan0", lan: "lan0"}
	if strings.Contains(f.renderRuleset(), "ip ttl") {
		t.Fatal("TTL rule present with block_tethering off")
	}
	f.blockTethering = true
	if !strings.Contains(f.renderRuleset(), "ip ttl != { 63, 127 } drop") {
		t.Fatal("TTL rule missing with block_tethering on")
	}
}

// The script of SetBlockTethering only replaces the rules of from_client,
// the same as the ruleset's.
func TestTetheringScript(t *testing.T) {
	f := &Firewall{wan: "wan0", lan: "lan0", blockTethering: true}
	script := f.render(tethering)
	if !strings.HasPrefix(script, "flush chain inet netaccess from_client\n") || strings.Contains(script, "delete") ||
		strings.Contains(script, "\tset ") {
		t.Fatalf("script touches more than from_client:\n%s", script)
	}
	_, chain, _ := strings.Cut(f.renderRuleset(), "chain from_client {")
	chain, _, _ = strings.Cut(chain, "\n\t}")
	if !strings.Contains(script, chain) || !strings.Contains(chain, "ip ttl != { 63, 127 } drop") {
		t.Fatalf("script:\n%s\nruleset's chain:%s", script, chain)
	}
	f.blockTethering = false
	if strings.Contains(f.render(tethering), "ip ttl") {
		t.Fatal("TTL rule present with block_tethering off")
	}
}

func TestRulesetWANSSH(t *testing.T) {
	f := &Firewall{wan: "wan0", lan: "lan0"}
	const rule = `iifname "wan0" tcp dport 22 accept`
	if strings.Contains(f.renderRuleset(), rule) {
		t.Fatal("SSH open on the WAN with wan_ssh off")
	}
	f.wanSSH = true
	if !strings.Contains(f.renderRuleset(), rule) {
		t.Fatal("SSH rule missing with wan_ssh on")
	}
}

func TestRulesetWalledGardenTimeout(t *testing.T) {
	f := &Firewall{wan: "wan0", lan: "lan0"}
	_, set, _ := strings.Cut(f.renderRuleset(), "set walled_garden {")
	set, _, _ = strings.Cut(set, "}")
	if !strings.Contains(set, "flags timeout") || !strings.Contains(set, "timeout 1h") {
		t.Fatalf("walled_garden set has no 1h timeout:%s}", set)
	}
}
