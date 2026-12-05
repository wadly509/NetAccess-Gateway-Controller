// Package config loads and validates the gateway configuration file.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
)

// CaptiveDNSPort is where the captive resolver, which answers clients that
// are not logged in, listens on the LAN address.
const CaptiveDNSPort = 5300

// Config is the gateway configuration, read from a JSON file.
type Config struct {
	WANInterface   string   `json:"wan_interface"`
	LANInterface   string   `json:"lan_interface"`
	LANAddress     string   `json:"lan_address"` // gateway address on the LAN, with prefix (e.g. 10.10.0.1/24)
	DHCPStart      string   `json:"dhcp_start"`
	DHCPEnd        string   `json:"dhcp_end"`
	DHCPLease      string   `json:"dhcp_lease"` // dnsmasq lease time (e.g. 12h)
	DNSUpstream    []string `json:"dns_upstream"`
	WalledGarden   []string `json:"walled_garden"` // domains clients can resolve before logging in
	DataDir        string   `json:"data_dir"`
	BlockTethering bool     `json:"block_tethering"`
	WANSSH         bool     `json:"wan_ssh"` // accept SSH (tcp 22) from the WAN

	LANPrefix netip.Prefix `json:"-"` // parsed from LANAddress
}

// Load reads the config file at path, applies defaults and validates it.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg := &Config{
		DHCPLease:   "12h",
		DNSUpstream: []string{"1.1.1.1", "8.8.8.8"},
		DataDir:     "/var/lib/netaccess",
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// LANIP returns the gateway's own address on the LAN.
func (c *Config) LANIP() netip.Addr { return c.LANPrefix.Addr() }

func (c *Config) validate() error {
	if c.WANInterface == "" || c.LANInterface == "" {
		return errors.New("wan_interface and lan_interface are required")
	}
	p, err := netip.ParsePrefix(c.LANAddress)
	if err != nil || !p.Addr().Is4() {
		return errors.New("lan_address must be an IPv4 address with prefix, e.g. 10.10.0.1/24")
	}
	// Bandwidth classes are numbered from the low 16 bits of the client IP.
	if p.Bits() < 16 {
		return errors.New("lan_address prefix must be /16 or longer")
	}
	c.LANPrefix = p
	for _, s := range []string{c.DHCPStart, c.DHCPEnd} {
		if a, err := netip.ParseAddr(s); err != nil || !p.Contains(a) {
			return fmt.Errorf("dhcp_start and dhcp_end must be addresses inside %s", p.Masked())
		}
	}
	return nil
}
