package dnsmasq

import (
	"net/netip"
	"strings"
	"testing"

	"netaccess/gateway/internal/config"
)

func TestCaptiveConfig(t *testing.T) {
	cfg := &config.Config{
		LANPrefix:    netip.MustParsePrefix("10.10.0.1/24"),
		DNSUpstream:  []string{"1.1.1.1", "8.8.8.8"},
		WalledGarden: []string{"wikipedia.org"},
	}
	conf := CaptiveConfig(cfg)
	for _, line := range []string{
		"port=5300",
		"address=/#/10.10.0.1",
		"local=/#/",
		"server=/wikipedia.org/1.1.1.1",
		"server=/wikipedia.org/8.8.8.8",
		"nftset=/wikipedia.org/4#inet#netaccess#walled_garden",
	} {
		if !strings.Contains(conf, line+"\n") {
			t.Errorf("missing %q in:\n%s", line, conf)
		}
	}
	// Only walled garden domains may be forwarded.
	if strings.Count(conf, "server=") != 2 {
		t.Errorf("unexpected upstream servers in:\n%s", conf)
	}
}
