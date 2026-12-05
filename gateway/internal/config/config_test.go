package config

import (
	"os"
	"path/filepath"
	"testing"
)

func load(t *testing.T, content string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gateway.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestLoad(t *testing.T) {
	cfg, err := load(t, `{"wan_interface": "wan0", "lan_interface": "lan0", "lan_address": "10.10.0.1/24",
		"dhcp_start": "10.10.0.100", "dhcp_end": "10.10.0.200"}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LANIP().String() != "10.10.0.1" || cfg.DHCPLease != "12h" || cfg.DataDir != "/var/lib/netaccess" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestLoadRejects(t *testing.T) {
	for name, content := range map[string]string{
		"prefix too big": `{"wan_interface": "wan0", "lan_interface": "lan0", "lan_address": "10.0.0.1/8",
			"dhcp_start": "10.0.0.100", "dhcp_end": "10.0.0.200"}`,
		"range outside LAN": `{"wan_interface": "wan0", "lan_interface": "lan0", "lan_address": "10.10.0.1/24",
			"dhcp_start": "10.10.1.100", "dhcp_end": "10.10.1.200"}`,
		"no interfaces": `{"lan_address": "10.10.0.1/24", "dhcp_start": "10.10.0.100", "dhcp_end": "10.10.0.200"}`,
	} {
		if _, err := load(t, content); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
