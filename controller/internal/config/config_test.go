package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, content string) (*Config, error) {
	path := filepath.Join(t.TempDir(), "controller.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := load(t, `{"tls": "self", "hosts": ["192.168.1.10"], "database_url": "postgres:///netaccess"}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":443" || cfg.DataDir != "/var/lib/netaccess-controller" {
		t.Fatalf("defaults not applied: %+v", cfg)
	}
}

func TestLoadACME(t *testing.T) {
	cfg, err := load(t, `{"tls": "acme", "hosts": ["ctrl.example.com"], "acme_email": "ops@example.com", "database_url": "postgres:///netaccess"}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TLS != "acme" || cfg.ACMEEmail != "ops@example.com" {
		t.Fatalf("acme config not read: %+v", cfg)
	}
}

func TestLoadInvalid(t *testing.T) {
	for _, c := range []struct{ config, want string }{
		{`{"hosts": ["a"], "database_url": "x"}`, `tls must be "self" or "acme"`},
		{`{"tls": "letsencrypt", "hosts": ["a"], "database_url": "x"}`, `tls must be "self" or "acme"`},
		{`{"tls": "acme", "hosts": ["ctrl.example.com", "203.0.113.7"], "database_url": "x"}`, "203.0.113.7 is an IP address"},
		{`{"tls": "self", "database_url": "x"}`, "hosts is required"},
		{`{"tls": "self", "hosts": [""], "database_url": "x"}`, "empty entry"},
		{`{"tls": "self", "hosts": ["a"]}`, "database_url is required"},
		{`{"tls": `, "parse"},
	} {
		if _, err := load(t, c.config); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", c.config, err, c.want)
		}
	}
}
