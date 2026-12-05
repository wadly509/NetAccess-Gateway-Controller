// Package config loads and validates the controller configuration file.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// Config is the controller configuration, read from a JSON file
// (docs/controller-konsepsyon.md, section 1.5).
type Config struct {
	Listen      string   `json:"listen"` // HTTPS address, e.g. :443
	TLS         string   `json:"tls"`    // "self": a certificate the controller makes for itself
	Hosts       []string `json:"hosts"`  // names and IP addresses gateways use to reach the controller
	DatabaseURL string   `json:"database_url"`
	DataDir     string   `json:"data_dir"`
}

// Load reads the config file at path, applies defaults and validates it.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg := &Config{
		Listen:  ":443",
		DataDir: "/var/lib/netaccess-controller",
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

func (c *Config) validate() error {
	// "acme" (Let's Encrypt, for the cloud) comes with stage 1.
	if c.TLS != "self" {
		return fmt.Errorf(`tls must be "self", got %q`, c.TLS)
	}
	if len(c.Hosts) == 0 {
		return errors.New("hosts is required: the names and IP addresses gateways use to reach the controller")
	}
	for _, h := range c.Hosts {
		if h == "" {
			return errors.New("hosts has an empty entry")
		}
	}
	if c.DatabaseURL == "" {
		return errors.New("database_url is required")
	}
	return nil
}
